"""Tests for scripts/ci_shard.py. Run: python3 -B scripts/test_ci_shard.py"""
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import ci_shard  # noqa: E402


class ParseShardTest(unittest.TestCase):
    def test_valid(self):
        self.assertEqual(ci_shard.parse_shard("1/3"), (1, 3))
        self.assertEqual(ci_shard.parse_shard("3/3"), (3, 3))

    def test_invalid(self):
        for raw in ["0/3", "4/3", "1", "1/0", "a/3", "1/3/2", "-1/3", "", " 1/3"]:
            with self.subTest(raw=raw), self.assertRaises(ValueError):
                ci_shard.parse_shard(raw)


class AssignTest(unittest.TestCase):
    packages = {f"hiops/p{i:02d}": True for i in range(30)}
    timings = {f"hiops/p{i:02d}": (i * 37) % 101 for i in range(25)}  # p25..p29 unknown

    def test_every_package_in_exactly_one_shard(self):
        for total in (1, 2, 3, 4, 7, 40):
            shards, sums = ci_shard.assign(self.packages, self.timings, total)
            flat = [p for s in shards for p in s]
            self.assertEqual(len(flat), len(set(flat)))
            self.assertEqual(set(flat), set(self.packages))
            self.assertEqual(len(shards), total)
            self.assertEqual(len(sums), total)

    def test_deterministic(self):
        first = ci_shard.assign(self.packages, self.timings, 3)
        reordered = dict(reversed(list(self.packages.items())))
        self.assertEqual(ci_shard.assign(reordered, self.timings, 3), first)

    def test_longest_first_balances(self):
        packages = {p: True for p in ["a", "b", "c", "d", "e", "f"]}
        timings = {"a": 530, "b": 504, "c": 246, "d": 155, "e": 98, "f": 94}
        shards, sums = ci_shard.assign(packages, timings, 3)
        self.assertEqual(shards, [["a"], ["b"], ["c", "d", "e", "f"]])
        self.assertEqual(sums, [530.0, 504.0, 593.0])
        # Heaviest first inside a shard.
        self.assertEqual(shards[2][0], "c")

    def test_weights_unknown_and_untested(self):
        packages = {"known": True, "unknown": True, "untested": False}
        shards, sums = ci_shard.assign(packages, {"known": 3, "untested": 999}, 1)
        self.assertEqual(sums, [3.0 + ci_shard.DEFAULT_SECONDS + ci_shard.NO_TEST_SECONDS])
        self.assertEqual(shards[0], ["unknown", "known", "untested"])

    def test_untested_packages_spread(self):
        packages = {"big": True, **{f"untested{i}": False for i in range(6)}}
        shards, _ = ci_shard.assign(packages, {"big": 100}, 3)
        self.assertEqual([len(s) for s in shards], [1, 3, 3])


class SplitTest(unittest.TestCase):
    source = """package demo
func TestMain(m *testing.M) {}
func TestB(t *testing.T) {}
func TestA(t *testing.T) {}
func Testlower(t *testing.T) {}
func Test_x(t *testing.T) {}
func FuzzF(f *testing.F) {}
func ExampleE() {}
func (s *suite) TestMethod(t *testing.T) {}
func helper() {}
"""

    def test_names_follow_go_rules(self):
        self.assertEqual(ci_shard.test_names([self.source, "func TestC(t *testing.T) {}\n"]),
                         ["ExampleE", "FuzzF", "TestA", "TestB", "TestC", "Test_x"])

    def test_partition_covers_every_name_once_and_balances_weights(self):
        names = [f"T{i:02d}" for i in range(9)]
        for parts in (2, 3, 4):
            groups = ci_shard.partition(names, parts)
            flat = [n for g in groups for n in g]
            self.assertEqual(sorted(flat), names)
            self.assertLessEqual(max(map(len, groups)) - min(map(len, groups)), 1)
        weights = {"T00": 90, "T01": 50, "T02": 40}
        groups = ci_shard.partition(["T00", "T01", "T02", "T03"], 2, weights)
        # Unknown T03 weighs the average of the known ones, 60: 90+40 against 60+50.
        self.assertEqual(groups, [["T00", "T02"], ["T01", "T03"]])

    def test_part_flags_run_then_skip_the_rest(self):
        names = ["TestA", "TestB", "TestC", "TestD"]
        groups = ci_shard.partition(names, 3)
        self.assertEqual(ci_shard.part_flags(names, 1, 3), ["-run", "^(?:" + "|".join(groups[0]) + ")$"])
        self.assertEqual(ci_shard.part_flags(names, 2, 3), ["-run", "^(?:" + "|".join(groups[1]) + ")$"])
        # The last part skips the others, so a test the scan missed still runs there.
        self.assertEqual(ci_shard.part_flags(names, 3, 3), ["-skip", "^(?:" + "|".join(groups[0] + groups[1]) + ")$"])
        self.assertEqual(ci_shard.part_flags(["TestA"], 1, 2), ["-run", "^(?:TestA)$"])
        self.assertEqual(ci_shard.part_flags(["TestA"], 2, 2), ["-skip", "^(?:TestA)$"])
        self.assertEqual(ci_shard.part_flags([], 1, 2), ["-run", "^$"])
        self.assertEqual(ci_shard.part_flags([], 2, 2), [])

    def test_units_and_parse_unit(self):
        self.assertEqual(ci_shard.units({"a": True, "b": True, "c": False}, {"a": 2, "c": 3}),
                         {"a@1/2": True, "a@2/2": True, "b": True, "c": False})
        self.assertEqual(ci_shard.parse_unit("hiops/x@2/3"), ("hiops/x", 2, 3))
        self.assertEqual(ci_shard.parse_unit("hiops/x"), ("hiops/x", None, None))
        for bad in ["hiops/x@0/2", "hiops/x@3/2", "hiops/x@1/1", "hiops/x@a/2", "hiops/x@1"]:
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                ci_shard.parse_unit(bad)

    def test_parts_weigh_their_share(self):
        packages = ci_shard.units({"big": True, "small": True}, {"big": 2})
        shards, sums = ci_shard.assign(packages, {"big": 300, "small": 100}, 3)
        self.assertEqual(sorted(sums), [100.0, 150.0, 150.0])
        self.assertEqual(sorted(p for s in shards for p in s), ["big@1/2", "big@2/2", "small"])


class FullRunTest(unittest.TestCase):
    def test_all_parts_and_whole_quick_packages(self):
        # Run the package-selection block of scripts/ci against a synthetic
        # go list. Check default, explicit shards and the non-isolated quick run.
        script = Path(__file__).with_name("ci").read_text(encoding="utf-8")
        root = Path(__file__).resolve().parent.parent
        start = script.index("cd backend\n")
        end = script.index('if [[ "$quick" == 1 ]]; then\n  begin_step', start)
        select = script[start:end] + '\nprintf "%s\\n" "${go_pkgs[@]}"\n'
        with tempfile.TemporaryDirectory() as tmp:
            go = Path(tmp, "go")
            go.write_text(
                "#!/bin/sh\n"
                'test "$1" = list || exit 9\n'
                'test "$PWD" = "$root/backend" || exit 8\n'
                'echo "hiops/internal/app/test 0 2"\n'
                'echo "hiops/internal/delivery/workflow/test 1 1"\n'
                'echo "hiops/internal/deploy/api/test 0 3"\n'
                'echo "hiops/cmd/cli 0 0"\n'
                'echo "hiops/other/test 2 0"\n',
                encoding="utf-8",
            )
            go.chmod(0o700)

            def packages(shard="", quick=False):
                res = subprocess.run(
                    ["bash", "-euc", select], capture_output=True, text=True, check=True,
                    cwd=root,
                    env=dict(os.environ, root=str(root), PATH=tmp + os.pathsep + os.environ["PATH"],
                             shard=shard, quick="1" if quick else "0"),
                )
                return res.stdout.splitlines()

            whole = ["hiops/internal/app/test", "hiops/internal/delivery/workflow/test",
                     "hiops/internal/deploy/api/test", "hiops/cmd/cli", "hiops/other/test"]
            _, split, _ = ci_shard.load_table(ci_shard.TIMINGS)
            expected = list(ci_shard.units({p: p.endswith("/test") for p in whole}, split))
            self.assertCountEqual(packages(), expected)
            self.assertCountEqual(packages("1/2") + packages("2/2"), expected)
            self.assertEqual(packages(quick=True), ["./..."])
            self.assertCountEqual(packages("1/2", True) + packages("2/2", True), whole)


class InputTest(unittest.TestCase):
    def test_parse_go_list(self):
        text = "hiops/a 1 0\nhiops/b 0 0\nhiops/c 0 2\n"
        self.assertEqual(ci_shard.parse_go_list(text), {"hiops/a": True, "hiops/b": False, "hiops/c": True})
        with self.assertRaises(ValueError):
            ci_shard.parse_go_list("")
        with self.assertRaises(ValueError):
            ci_shard.parse_go_list("warning: something\n")

    def test_load_timings_rejects_bad_values(self):
        for seconds in ({"a": -1}, {"a": "5"}, {"a": True}, ["a"]):
            with self.subTest(seconds=seconds), tempfile.NamedTemporaryFile("w", suffix=".json") as f:
                json.dump({"seconds": seconds}, f)
                f.flush()
                with self.assertRaises(ValueError):
                    ci_shard.load_timings(f.name)

    def test_load_table_rejects_bad_split_and_tests(self):
        for extra in ({"split": {"a": 1}}, {"split": {"a": True}}, {"split": {"a": 17}}, {"split": ["a"]},
                      {"tests": {"a": {"T": -1}}}, {"tests": {"a": ["T"]}}, {"tests": []}):
            with self.subTest(extra=extra), tempfile.NamedTemporaryFile("w", suffix=".json") as f:
                json.dump({"seconds": {"a": 1}, **extra}, f)
                f.flush()
                with self.assertRaises(ValueError):
                    ci_shard.load_table(f.name)

    def test_committed_timings_file(self):
        seconds, split, tests = ci_shard.load_table(ci_shard.TIMINGS)
        self.assertGreater(len(seconds), 50)
        for pkg in seconds:
            self.assertTrue(pkg.startswith("hiops/"), pkg)
        # Every split package has a recorded time and its own test weights.
        for pkg in split:
            self.assertIn(pkg, seconds)
        for pkg in tests:
            self.assertIn(pkg, split)

    def test_configured_parts_cover_package_sources(self):
        root = Path(__file__).resolve().parent.parent
        _, split, weights = ci_shard.load_table(ci_shard.TIMINGS)
        for pkg, parts in split.items():
            with self.subTest(package=pkg):
                folder = root / "backend" / pkg.removeprefix("hiops/")
                names = ci_shard.test_names(p.read_text(encoding="utf-8") for p in folder.glob("*_test.go"))
                self.assertGreaterEqual(len(names), parts)
                # Run the actual filters against the package and one name
                # missed by the scanner. Only the last part should pick it up.
                expected = [*names, "TestNotInSourceScan"]
                selected = []
                for i in range(1, parts + 1):
                    flag, pattern = ci_shard.part_flags(names, i, parts, weights.get(pkg))
                    rx = re.compile(pattern)
                    group = [name for name in expected if bool(rx.fullmatch(name)) == (flag == "-run")]
                    self.assertTrue(group)
                    self.assertEqual("TestNotInSourceScan" in group, i == parts)
                    selected.extend(group)
                self.assertCountEqual(selected, expected)


if __name__ == "__main__":
    unittest.main(verbosity=1)
