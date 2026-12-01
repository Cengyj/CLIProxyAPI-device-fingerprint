package codex

import (
	"bytes"
	"fmt"
	"io"
	"math/big"
	"strconv"

	"github.com/MoeForge/moego/json"
)

// DecodeFileMetadata preserves JSON numbers which a float64 round trip would
// change. File metadata survives refreshes and configuration saves, including
// extension fields that this version does not understand. Ordinary numbers
// retain their historical float64 type for existing metadata consumers.
func DecodeFileMetadata(data []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var metadata map[string]any
	if err := decoder.Decode(&metadata); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			err = fmt.Errorf("multiple JSON values in credential file")
		}
		return nil, err
	}
	return preserveFileNumberValues(metadata).(map[string]any), nil
}

func preserveFileNumberValues(value any) any {
	switch value := value.(type) {
	case map[string]any:
		for key, field := range value {
			value[key] = preserveFileNumberValues(field)
		}
	case []any:
		for i, field := range value {
			value[i] = preserveFileNumberValues(field)
		}
	case json.Number:
		f, err := value.Float64()
		if err != nil {
			return value
		}
		encoded, err := json.Marshal(f)
		if err != nil {
			return value
		}
		if value.String() == string(encoded) {
			return f
		}
		// Preserve an underflow, and avoid allocating a rational for arbitrary
		// exponents or very long extension values. A finite nonzero float and
		// this length bound also bound the rational's decimal exponent.
		if f == 0 {
			for _, c := range value.String() {
				if c == 'e' || c == 'E' {
					return f
				}
				if c >= '1' && c <= '9' {
					return value
				}
			}
			return f
		}
		if len(value) > 1024 {
			return value
		}
		original, ok := new(big.Rat).SetString(value.String())
		roundTrip, okRoundTrip := new(big.Rat).SetString(strconv.FormatFloat(f, 'g', -1, 64))
		if ok && okRoundTrip && original.Cmp(roundTrip) == 0 {
			return f
		}
	}
	return value
}
