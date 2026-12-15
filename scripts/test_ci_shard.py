"""Tests for scripts/ci_shard.py. Run: python3 -B scripts/test_ci_shard.py"""
import json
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

    def test_committed_timings_file(self):
        seconds = ci_shard.load_timings(ci_shard.TIMINGS)
        self.assertGreater(len(seconds), 50)
        for pkg in seconds:
            self.assertTrue(pkg.startswith("hiops/"), pkg)


if __name__ == "__main__":
    unittest.main(verbosity=1)
