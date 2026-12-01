package codex

import (
	"bytes"
	"math/big"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/MoeForge/moego/json"
)

func TestCodexTokenStoragePreservesTypedNumbers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credential.json")
	storage := &CodexTokenStorage{
		AccessToken: "synthetic",
		SIWC:        map[string]any{"access_token": "synthetic-siwc", "extension": json.Number("9007199254740993")},
	}
	if err := storage.SaveTokenToFile(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte("9007199254740993")) {
		t.Fatalf("typed extension value lost: %s, %v", data, err)
	}
}

func TestDecodeFileMetadataNumberCompatibility(t *testing.T) {
	for _, input := range []string{"0", "-0", "0.0", "-0e999999999", "1", "1.0", "1e0", "1e3", "0.1", "-3.75", "1e-7", "1000000000000000000"} {
		t.Run(input, func(t *testing.T) {
			data := []byte(`{"number":` + input + `}`)
			var legacy map[string]any
			if err := json.Unmarshal(data, &legacy); err != nil {
				t.Fatal(err)
			}
			got, err := DecodeFileMetadata(data)
			if err != nil || !reflect.DeepEqual(got, legacy) {
				t.Fatalf("legacy=%#v got=%#v err=%v", legacy, got, err)
			}
		})
	}
}

func TestDecodeFileMetadataPreservesUnknownNumbers(t *testing.T) {
	for _, input := range []string{"9007199254740993", "-9007199254740993", "18446744073709551615", "0.12345678901234567890123456789", "1e400", "1e-400", "1e-999999999"} {
		t.Run(input, func(t *testing.T) {
			data := []byte(`{"extension":[{"number":` + input + `}]}`)
			got, err := DecodeFileMetadata(data)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(got)
			if err != nil || !bytes.Equal(encoded, data) {
				t.Fatalf("got %s, want %s; err=%v", encoded, data, err)
			}
		})
	}
}

func TestDecodeFileMetadataRejectsTrailingInput(t *testing.T) {
	for _, input := range []string{`{} {}`, `{} broken`, `{"number":1`, `[]`, `{"number":NaN}`} {
		if _, err := DecodeFileMetadata([]byte(input)); err == nil {
			t.Fatalf("accepted %q", input)
		}
	}
	if got, err := DecodeFileMetadata([]byte("null \n")); err != nil || got != nil {
		t.Fatalf("null = %#v, %v", got, err)
	}
}

func TestDecodeFileMetadataSeededDecimalRoundTrips(t *testing.T) {
	random := rand.New(rand.NewSource(20261130))
	for i := range 1000 {
		digits := make([]byte, 1+random.Intn(90))
		for j := range digits {
			digits[j] = byte('0' + random.Intn(10))
		}
		digits[0] = byte('1' + random.Intn(9))
		input := string(digits)
		if len(digits) > 1 && i%2 == 0 {
			input = string(digits[:1]) + "." + string(digits[1:])
		}
		if i%3 == 0 {
			input = "-" + input
		}
		got, err := DecodeFileMetadata([]byte(`{"value":` + input + `}`))
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(got["value"])
		if err != nil {
			t.Fatal(err)
		}
		before, okBefore := new(big.Rat).SetString(input)
		after, okAfter := new(big.Rat).SetString(string(encoded))
		if !okBefore || !okAfter || before.Cmp(after) != 0 {
			t.Fatalf("seed 20261130 case %d: %s became %s", i, input, encoded)
		}
	}
}
