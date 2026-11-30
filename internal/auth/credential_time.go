package auth

import (
	"strconv"
	"strings"
	"time"

	"github.com/MoeForge/moego/json"
)

// ParseCredentialTime accepts the timestamp formats supported in credential metadata.
func ParseCredentialTime(v any) (time.Time, bool) {
	switch value := v.(type) {
	case string:
		s := strings.TrimSpace(value)
		if s == "" {
			return time.Time{}, false
		}
		layouts := []string{
			time.RFC3339,
			time.RFC3339Nano,
			"2006-01-02 15:04:05",
			"2006-01-02 15:04",
			"2006-01-02T15:04:05Z07:00",
		}
		for _, layout := range layouts {
			if ts, err := time.Parse(layout, s); err == nil {
				return ts, true
			}
		}
		if unix, err := strconv.ParseInt(s, 10, 64); err == nil {
			return CredentialUnixTime(unix), true
		}
	case float64:
		return CredentialUnixTime(int64(value)), true
	case int:
		return CredentialUnixTime(int64(value)), true
	case int32:
		return CredentialUnixTime(int64(value)), true
	case int64:
		return CredentialUnixTime(value), true
	case json.Number:
		if i, err := value.Int64(); err == nil {
			return CredentialUnixTime(i), true
		}
		if f, err := value.Float64(); err == nil {
			return CredentialUnixTime(int64(f)), true
		}
	}
	return time.Time{}, false
}

// CredentialUnixTime reads Unix seconds and legacy millisecond timestamps.
func CredentialUnixTime(raw int64) time.Time {
	if raw <= 0 {
		return time.Time{}
	}
	// Heuristic: treat values with millisecond precision (>1e12) accordingly.
	if raw > 1_000_000_000_000 {
		return time.UnixMilli(raw)
	}
	return time.Unix(raw, 0)
}
