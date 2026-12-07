package legacydelivery

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestLegacyJDK8ServiceKeys(t *testing.T) {
	for _, row := range [][3]string{
		{"stack", "İ", "stack_i\u0307"}, {"stack", "i", "stack_i"},
		{"a_b", "c", "a_b_c"}, {"a", "b_c", "a_b_c"},
		{"ΟΣ", "x", "οσ_x"}, {"ΟΣ-", "x", "ος-_x"},
		{"Ა", "x", "Ა_x"}, {"ა", "x", "ა_x"}, {"𐐀", "x", "𐐨_x"},
	} {
		if got := serviceParameterDedupKey(row[0], row[1]); got != row[2] {
			t.Errorf("key (%U, %U) = %U, want %U", []rune(row[0]), []rune(row[1]), []rune(got), []rune(row[2]))
		}
	}
	for _, row := range [][2]string{
		{"𐐀Σ", "𐐨ς"}, {"𐐀Σ_x", "𐐨σ_x"}, {"m_𐐀Σ", "m_𐐨σ"}, {"𐐀Σ-_x", "𐐨ς-_x"},
		{"中'𐐀_Σ", "中'𐐨_σ"}, {"𐐀_𐐀Σა@", "𐐨_𐐨σა@"},
	} {
		if got := java8RootLower(row[0]); got != row[1] {
			t.Errorf("UTF-16 boundary for %U produced %U", []rune(row[0]), []rune(got))
		}
	}
	for _, row := range []struct {
		left, right string
		equal       bool
	}{
		{"İ", "i", true}, {"ı", "I", true}, {"Σ", "ς", true},
		{"Ა", "ა", false}, {"𐐀", "𐐨", false},
	} {
		if (templateMappingFold(row.left) == templateMappingFold(row.right)) != row.equal {
			t.Errorf("mapping comparison (%U, %U) != %t", []rune(row.left), []rune(row.right), row.equal)
		}
	}
}

func TestLegacyJDK8ServiceKeyOracle(t *testing.T) {
	// Java8ServiceKeys digests records each scalar and UTF-8 output as two
	// big-endian u32 fields (input and output length) followed by the output.
	for _, contract := range []struct {
		name, expected string
		apply          func(string) string
	}{
		{"root-lower", "426016fb26e460aefa6c6e52563fca3ae0a0b165baa442bcdbe193316547f722", java8RootLower},
		{"mapping-fold", "8a32350814b142b1b660cabdf7977ba4b60e988483d202252976e71165895868", templateMappingFold},
	} {
		t.Run(contract.name, func(t *testing.T) {
			digest := sha256.New()
			var record [8 + 2*utf8.UTFMax]byte
			for r := rune(0); r <= utf8.MaxRune; r++ {
				if !utf8.ValidRune(r) {
					continue
				}
				output := contract.apply(string(r))
				binary.BigEndian.PutUint32(record[:4], uint32(r))
				binary.BigEndian.PutUint32(record[4:8], uint32(len(output)))
				_, _ = digest.Write(append(record[:8], output...))
			}
			if got := hex.EncodeToString(digest.Sum(nil)); got != contract.expected {
				t.Fatalf("JDK 8 scalar digest %s, want %s", got, contract.expected)
			}
		})
	}
	path := os.Getenv("LIVEOPS_TEST_JDK8_SERVICE_KEYS")
	if path != "" {
		t.Run("corpus", func(t *testing.T) { checkJDK8ServiceKeyCorpus(t, path) })
	}
}

func checkJDK8ServiceKeyCorpus(t *testing.T, path string) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	input := bufio.NewScanner(file)
	var lower, equal int
	for input.Scan() {
		fields := strings.Split(input.Text(), "\t")
		if len(fields) < 3 {
			t.Fatal("invalid oracle row")
		}
		left, err := base64.StdEncoding.DecodeString(fields[1])
		if err != nil {
			t.Fatal(err)
		}
		right, err := base64.StdEncoding.DecodeString(fields[2])
		if err != nil {
			t.Fatal(err)
		}
		switch fields[0] {
		case "L":
			lower++
			if got := java8RootLower(string(left)); got != string(right) {
				t.Fatalf("root lowercase %U = %U, Java = %U", []rune(string(left)), []rune(got), []rune(string(right)))
			}
		case "E":
			equal++
			if len(fields) != 4 || (templateMappingFold(string(left)) == templateMappingFold(string(right))) != (fields[3] == "true") {
				t.Fatalf("JDK 8 mapping comparison diverged at %U and %U", []rune(string(left)), []rune(string(right)))
			}
		default:
			t.Fatal("unknown oracle row kind")
		}
	}
	if err := input.Err(); err != nil {
		t.Fatal(err)
	}
	if lower != 1362140 || equal != 317440 {
		t.Fatalf("incomplete oracle %d lower rows, %d mapping comparisons", lower, equal)
	}
	t.Logf("compared %d lowercase results and %d mapping comparisons", lower, equal)
}
