package helps

import "testing"

// This experiment isolates fixed-value storage, not identity preparation.
// The retained sinks force each constructed value to escape inside the timer.
var (
	codexIdentityValueLayoutMapSink    map[string]string
	codexIdentityValueLayoutFieldsSink *codexIdentityValueLayoutFields
	codexIdentityValueLayoutReadSink   int
)

type codexIdentityValueLayoutFields struct {
	installation, session, conversation, thread, window, request string
}

func (v *codexIdentityValueLayoutFields) get(kind string) string {
	switch kind {
	case "installation":
		return v.installation
	case "session":
		return v.session
	case "conversation":
		return v.conversation
	case "thread":
		return v.thread
	case "window":
		return v.window
	case "request":
		return v.request
	default:
		return ""
	}
}

// Four metadata reads followed by the eight header kinds mirror the loops
// used by clientValue and ApplyCodexIdentityHeaders. This omits body mutation,
// crypto, parsing, snapshots and all other preparation costs deliberately.
var codexIdentityValueLayoutKinds = []string{
	"installation", "session", "thread", "window",
	"installation", "session", "session", "conversation", "thread", "window", "request", "turn",
}

func codexIdentityValueLayoutMapReads(v map[string]string) int {
	n := len(v["installation"]) + len(v["session"]) + len(v["thread"])
	for _, kind := range codexIdentityValueLayoutKinds {
		n += len(v[kind])
	}
	return n
}

func codexIdentityValueLayoutFieldsReads(v *codexIdentityValueLayoutFields) int {
	n := len(v.installation) + len(v.session) + len(v.thread)
	for _, kind := range codexIdentityValueLayoutKinds {
		n += len(v.get(kind))
	}
	return n
}

func BenchmarkCodexIdentityValuesLayout(b *testing.B) {
	input := codexIdentityValueLayoutFields{
		installation: "6b185ee7-0e21-4b70-b3d2-24d11d9e5137",
		session:      "019b2000-1234-7abc-8def-0123456789ab",
		conversation: "019b2000-1234-7abc-8def-0123456789ab",
		thread:       "synthetic-thread-34ba06d4d7f0732e",
		window:       "synthetic-window-34ba06d4d7f0732e:2",
		request:      "019b2000-2345-7abc-8def-0123456789ab",
	}
	newMap := func() map[string]string {
		return map[string]string{
			"installation": input.installation, "session": input.session,
			"conversation": input.conversation, "thread": input.thread,
			"window": input.window, "request": input.request,
		}
	}
	preparedMap := newMap()
	want := codexIdentityValueLayoutMapReads(preparedMap)
	if want == 0 || codexIdentityValueLayoutFieldsReads(&input) != want {
		b.Fatal("fixed-value benchmark fixtures disagree")
	}
	b.Run("ConstructRead/map", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			values := newMap()
			codexIdentityValueLayoutReadSink = codexIdentityValueLayoutMapReads(values)
			codexIdentityValueLayoutMapSink = values
		}
	})
	b.Run("ConstructRead/fields", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			values := input
			codexIdentityValueLayoutReadSink = codexIdentityValueLayoutFieldsReads(&values)
			codexIdentityValueLayoutFieldsSink = &values
		}
	})
	b.Run("ReadOnly/map", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			codexIdentityValueLayoutReadSink = codexIdentityValueLayoutMapReads(preparedMap)
		}
	})
	b.Run("ReadOnly/fields", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			codexIdentityValueLayoutReadSink = codexIdentityValueLayoutFieldsReads(&input)
		}
	})
}
