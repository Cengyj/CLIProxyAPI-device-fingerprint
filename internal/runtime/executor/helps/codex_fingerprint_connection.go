package helps

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/MoeForge/moego/ojson"
)

// CodexFingerprintConnectionKey describes the final actual handshake headers.
// Per-turn metadata and refreshed bearer tokens do not force a new connection.
// The existing executor separately partitions target, proxy, auth and SIWC.
func CodexFingerprintConnectionKey(ctx context.Context, headers http.Header) string {
	snapshot := fingerprintView(ctx)
	if snapshot == nil {
		return ""
	}
	return codexFingerprintHandshakeKey(snapshot, headers)
}

// Keep local scratch space off the disabled path.
func codexFingerprintHandshakeKey(snapshot *CodexFingerprintSnapshot, headers http.Header) string {
	// Only this in-memory connection compares keys. Length framing separates
	// every owner component and every occurrence, including opaque bytes.
	// Keep the usual header set local. Additional fields and longer names
	// grow normally and never truncate handshake data.
	type headerName struct {
		original   string
		start, end int
	}
	var short [20]headerName
	names := short[:0]
	var scratch [384]byte
	folded := scratch[:0]
	for name, values := range headers {
		if len(values) == 0 {
			continue
		}
		start := len(folded)
		folded = appendCodexLowerName(folded, name)
		lower := folded[start:]
		if string(lower) != "authorization" {
			names = append(names, headerName{name, start, len(folded)})
		}
	}
	// net/http orders case variants lexically before writing their values.
	slices.SortFunc(names, func(a, b headerName) int {
		if v := bytes.Compare(folded[a.start:a.end], folded[b.start:b.end]); v != 0 {
			return v
		}
		return cmp.Compare(a.original, b.original)
	})
	var local [1536]byte
	buf := appendCodexIdentityParts(local[:0], snapshot.CredentialID, snapshot.Generation, string(snapshot.Mode), snapshot.IdentityProfile, snapshot.Namespace, snapshot.Caller)
	for _, name := range names {
		lower := folded[name.start:name.end]
		for _, value := range headers[name.original] {
			buf = binary.BigEndian.AppendUint32(buf, uint32(len(lower)))
			buf = append(buf, lower...)
			if string(lower) == "x-codex-turn-metadata" && ojson.Valid(value) {
				if root := ojson.Parse(value); root.IsObject() {
					buf = appendCodexHandshakeMetadata(buf, root)
					continue
				}
			}
			buf = appendCodexIdentityParts(buf, "raw", value)
		}
	}
	digest := sha256.Sum256(buf)
	var encoded [sha256.Size * 2]byte
	hex.Encode(encoded[:], digest[:])
	return string(encoded[:])
}

// Only the in-process handshake comparison consumes this encoding. Keep
// typed, length-framed tokens, ordered arrays and stable duplicate names.
// No parsed tree or output JSON is created. All offsets are request-local.
type codexHandshakeMember struct {
	start, keyEnd, end int
}

type codexHandshakeEncoder struct {
	buf     []byte
	members []codexHandshakeMember
	reorder []byte
}

func appendCodexHandshakeMetadata(dst []byte, root ojson.Result) []byte {
	dst = appendCodexIdentityParts(dst, "object")
	// Keep the large structured path separate so the ordinary handshake buffer stays on the stack.
	e := codexHandshakeEncoder{buf: make([]byte, 0, min(4096, len(root.Raw)+96)), members: make([]codexHandshakeMember, 0, 12)}
	e.appendValue(root, 0)
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(e.buf)))
	return append(dst, e.buf...)
}

func (e *codexHandshakeEncoder) appendString(v ojson.Result) {
	if codexHandshakeLossless(v) {
		e.buf = appendCodexIdentityParts(append(e.buf, 's'), v.Str)
	} else {
		e.buf = appendCodexIdentityParts(append(e.buf, 'q'), v.Raw)
	}
}

func (e *codexHandshakeEncoder) appendValue(node ojson.Result, depth int) {
	switch {
	case depth >= 64:
		// Bound repeated scans of nested input, including its exact spelling.
		e.buf = appendCodexIdentityParts(append(e.buf, 'r'), node.Raw)
	case node.IsObject():
		e.buf = append(e.buf, '{')
		base := len(e.members)
		node.ForEach(func(key, value ojson.Result) bool {
			if depth == 0 {
				switch key.Str {
				case "turn_id", "turn-id", "turn_started_at_unix_ms":
					return true
				}
			}
			start := len(e.buf)
			e.appendString(key)
			endKey := len(e.buf)
			e.appendValue(value, depth+1)
			e.members = append(e.members, codexHandshakeMember{start, endKey, len(e.buf)})
			return true
		})
		e.orderMembers(e.members[base:])
		e.members = e.members[:base]
		e.buf = append(e.buf, '}')
	case node.IsArray():
		e.buf = append(e.buf, '[')
		node.ForEach(func(_, value ojson.Result) bool {
			e.appendValue(value, depth+1)
			return true
		})
		e.buf = append(e.buf, ']')
	case node.Type == ojson.String:
		e.appendString(node)
	default:
		e.buf = appendCodexIdentityParts(append(e.buf, 'v'), node.Raw)
	}
}

// Sort the encoded names, including their tags and lengths. Their order is
// immaterial except that equal names must retain the original value order.
func (e *codexHandshakeEncoder) orderMembers(fields []codexHandshakeMember) {
	compare := func(a, b codexHandshakeMember) int {
		return bytes.Compare(e.buf[a.start:a.keyEnd], e.buf[b.start:b.keyEnd])
	}
	if slices.IsSortedFunc(fields, compare) {
		return
	}
	start := fields[0].start
	slices.SortStableFunc(fields, compare)
	e.reorder = slices.Grow(e.reorder[:0], len(e.buf)-start)
	for _, f := range fields {
		e.reorder = append(e.reorder, e.buf[f.start:f.end]...)
	}
	copy(e.buf[start:], e.reorder)
}

// The input has already passed JSON syntax validation. Revisit the raw spelling
// only if the decoded text could contain a substitution. A literal U+FFFD or
// its escape is valid, but a lone surrogate or invalid UTF-8 must stay opaque.
func codexHandshakeLossless(value ojson.Result) bool {
	if !strings.ContainsRune(value.Str, utf8.RuneError) {
		return true
	}
	raw := value.Raw
	if !utf8.ValidString(raw) {
		return false
	}
	for {
		_, tail, found := strings.Cut(raw, `\`)
		if !found {
			return true
		}
		if len(tail) == 0 {
			return false
		}
		raw = tail[1:]
		if tail[0] != 'u' {
			continue
		}
		if len(raw) < 4 {
			return false
		}
		unit, err := strconv.ParseUint(raw[:4], 16, 16)
		if err != nil {
			return false
		}
		raw = raw[4:]
		if !utf16.IsSurrogate(rune(unit)) {
			continue
		}
		if len(raw) < 6 || !strings.HasPrefix(raw, `\u`) {
			return false
		}
		next, err := strconv.ParseUint(raw[2:6], 16, 16)
		if err != nil || utf16.DecodeRune(rune(unit), rune(next)) == utf8.RuneError {
			return false
		}
		raw = raw[6:]
	}
}

// Only HTTP field names are ASCII. Preserve the previous Unicode case
// mapping for SDK maps that could not have come from a network request.
func appendCodexLowerName(dst []byte, name string) []byte {
	base := len(dst)
	dst = append(dst, name...)
	for i, c := range dst[base:] {
		if c >= utf8.RuneSelf {
			return append(dst[:base], strings.ToLower(name)...)
		}
		if 'A' <= c && c <= 'Z' {
			dst[base+i] = c + ('a' - 'A')
		}
	}
	return dst
}
