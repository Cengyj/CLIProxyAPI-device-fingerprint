package executor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func TestCodexDeviceDirectImageStreamFailure(t *testing.T) {
	const rejected = "{\"type\":\"error\",\"error\":{\"code\":\"invalid_request_error\",\"message\":\"fixture rejection\"}}"
	const partial = "data: {\"type\":\"image_edit.partial_image\",\"b64_json\":\"AQ==\",\"partial_image_index\":0}\n\n"
	for _, tc := range []struct {
		name, wire        string
		status            int
		mode              config.CodexConvergenceMode
		apiKey, noSubject bool
	}{
		{"typed", "data: " + rejected + "\n\n", 400, config.CodexConvergenceDevice, false, false},
		{"untyped", "data: {\"error\":{\"code\":\"invalid_request_error\",\"message\":\"fixture rejection\"}}\n\n", 400, config.CodexConvergenceDevice, false, false},
		{"named", "event: error\ndata: {\"code\":\"invalid_request_error\",\"message\":\"fixture rejection\"}\n\n", 400, config.CodexConvergenceDevice, false, false},
		{"response failed", "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"invalid_request_error\",\"message\":\"fixture rejection\"}}}\n\n", 400, config.CodexConvergenceDevice, false, false},
		{"EOF without delimiter", "data: " + rejected, 400, config.CodexConvergenceDevice, false, false},
		{"partial then error", partial + "data: " + rejected + "\n\n", 400, config.CodexConvergenceDevice, false, false},
		{"completed", "data: {\"type\":\"image_edit.completed\",\"b64_json\":\"AA==\",\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}\n\n", 0, config.CodexConvergenceDevice, false, false},
		{"missing terminal", partial, 504, config.CodexConvergenceDevice, false, false},
		{"off passthrough", "data: " + rejected + "\n\n", 0, config.CodexConvergenceOff, false, false},
		{"API key excluded", "data: " + rejected + "\n\n", 0, config.CodexConvergenceDevice, true, false},
		{"validation only subject", "data: " + rejected + "\n\n", 400, config.CodexConvergenceDevice, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sends atomic.Int32
			transport := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				sends.Add(1)
				if r.URL.Path != "/images/edits" {
					t.Errorf("wrong direct path: %s", r.URL.Path)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(&codexImageErrorFragmentReader{data: strings.NewReader(tc.wire)})}, nil
			})
			cfg := codexIdentityIntegrationConfig()
			cfg.Codex.IdentityConvergence.Mode = tc.mode
			auth := codexIdentityIntegrationAuth("https://example.invalid")
			if tc.apiKey {
				auth = newCodexOpenAIImageTestAuth("https://example.invalid")
			}
			if tc.noSubject {
				auth.ID = ""
				auth.Metadata = map[string]any{"access_token": "oauth-fixture"}
			}
			capture := &multiProviderUsageCapture{alias: t.Name(), records: make(chan coreusage.Record, 4)}
			coreusage.RegisterNamedPlugin(t.Name(), capture)
			t.Cleanup(func() { coreusage.RegisterNamedPlugin(t.Name(), multiProviderNoopUsagePlugin{}) })
			ctx := coreusage.WithRequestedModelAlias(context.Background(), t.Name())
			ctx = context.WithValue(ctx, "cliproxy.roundtripper", transport)
			request := []byte("{\"model\":\"gpt-image-2\",\"prompt\":\"edit fixture\",\"stream\":true,\"images\":[{\"file_id\":\"file-source\"}]}")
			result, errStream := NewCodexExecutor(cfg).ExecuteStream(ctx, auth, core.Request{Model: "gpt-image-2", Payload: request}, codexOpenAIImageTestOptions(codexImagesEditsPath, true))
			if errStream != nil {
				t.Fatal(errStream)
			}
			var output bytes.Buffer
			var streamErr error
			for chunk := range result.Chunks {
				if chunk.Err != nil {
					if streamErr != nil || output.String() != tc.wire {
						t.Fatalf("duplicate or premature error: first=%v next=%v output=%q", streamErr, chunk.Err, output.String())
					}
					streamErr = chunk.Err
				}
				output.Write(chunk.Payload)
			}
			if output.String() != tc.wire || sends.Load() != 1 {
				t.Fatalf("raw stream changed or replayed: sends=%d output=%q", sends.Load(), output.String())
			}
			record := capture.await(t)
			if (streamErr != nil) != (tc.status != 0) || record.Failed != (tc.status != 0) {
				t.Fatalf("failure disposition: err=%v failed=%t want_status=%d", streamErr, record.Failed, tc.status)
			}
			if tc.status == 0 {
				if tc.name == "completed" && record.Detail.TotalTokens != 3 {
					t.Fatalf("completion lost usage: %+v", record.Detail)
				}
				return
			}
			var status interface{ StatusCode() int }
			if !errors.As(streamErr, &status) || status.StatusCode() != tc.status || record.Fail.StatusCode != tc.status {
				t.Fatalf("upstream cause/status lost: err=%v usage=%+v", streamErr, record.Fail)
			}
			var forwarded core.ForwardedStreamError
			if tc.status == 504 {
				if errors.As(streamErr, &forwarded) {
					t.Fatal("missing completion wrongly claims an error event was sent")
				}
				return
			}
			var stop interface{ IsRequestStop() bool }
			var scoped interface{ IsRequestScoped() bool }
			if !errors.As(streamErr, &forwarded) || !forwarded.StreamErrorPayloadSent() || !errors.As(streamErr, &stop) || !stop.IsRequestStop() {
				t.Fatalf("error event lost stop/forwarded semantics: %v", streamErr)
			}
			if errors.As(streamErr, &scoped) && scoped.IsRequestScoped() {
				t.Fatal("true upstream error was exempted as local input")
			}
		})
	}
}

type codexImageErrorFragmentReader struct{ data *strings.Reader }

func (r *codexImageErrorFragmentReader) Read(dst []byte) (int, error) {
	return r.data.Read(dst[:min(7, len(dst))])
}

type codexImageErrorHoldBody struct {
	data   *strings.Reader
	closed chan struct{}
	once   sync.Once
}

func (b *codexImageErrorHoldBody) Read(dst []byte) (int, error) {
	if b.data.Len() > 0 {
		return b.data.Read(dst)
	}
	<-b.closed
	return 0, io.EOF
}

func (b *codexImageErrorHoldBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

func TestCodexDeviceDirectImageErrorEndsBeforeEOF(t *testing.T) {
	const wire = "data: {\"type\":\"error\",\"error\":{\"code\":\"invalid_request_error\",\"message\":\"fixture rejection\"}}\n\n"
	body := &codexImageErrorHoldBody{data: strings.NewReader(wire), closed: make(chan struct{})}
	defer func() { _ = body.Close() }()
	var sends atomic.Int32
	transport := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		sends.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: body}, nil
	})
	ctx := context.WithValue(context.Background(), "cliproxy.roundtripper", transport)
	result, errStream := NewCodexExecutor(codexIdentityIntegrationConfig()).ExecuteStream(ctx, codexIdentityIntegrationAuth("https://example.invalid"), core.Request{
		Model: "gpt-image-2", Payload: []byte("{\"model\":\"gpt-image-2\",\"prompt\":\"edit\",\"stream\":true,\"images\":[{\"file_id\":\"file-source\"}]}"),
	}, codexOpenAIImageTestOptions(codexImagesEditsPath, true))
	if errStream != nil {
		t.Fatal(errStream)
	}
	done := make(chan []core.StreamChunk, 1)
	go func() {
		var chunks []core.StreamChunk
		for chunk := range result.Chunks {
			chunks = append(chunks, chunk)
		}
		done <- chunks
	}()
	select {
	case chunks := <-done:
		if len(chunks) != 2 || string(chunks[0].Payload) != wire || chunks[1].Err == nil || sends.Load() != 1 {
			t.Fatalf("terminal stream disposition: chunks=%+v sends=%d", chunks, sends.Load())
		}
		select {
		case <-body.closed:
		default:
			t.Fatal("terminal error left upstream body open")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("complete upstream error event waited for EOF")
	}
}
