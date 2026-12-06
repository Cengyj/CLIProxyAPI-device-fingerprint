package executor

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/MoeForge/moego/ojson"
	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestCodexIndexedImageReentryRechecksCredentialMode(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			var input bytes.Buffer
			writer := multipart.NewWriter(&input)
			if errWrite := writer.WriteField("prompt", "edit indexed source"); errWrite != nil {
				t.Fatal(errWrite)
			}
			for index, key := range []string{"image[4]", "image[1]"} {
				part, errPart := writer.CreateFormFile(key, "fixture.png")
				if errPart != nil {
					t.Fatal(errPart)
				}
				if _, errWrite := part.Write([]byte{byte(index + 1)}); errWrite != nil {
					t.Fatal(errWrite)
				}
			}
			if errClose := writer.Close(); errClose != nil {
				t.Fatal(errClose)
			}
			original := bytes.Clone(input.Bytes())
			var sends atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sends.Add(1)
				body, errRead := io.ReadAll(r.Body)
				if errRead != nil {
					t.Error(errRead)
					return
				}
				if r.URL.Path != "/responses" || ojson.GetBytes(body, "input.0.content.1.image_url").String() != "data:application/octet-stream;base64,AQ==" || ojson.GetBytes(body, "input.0.content.2.image_url").String() != "data:application/octet-stream;base64,Ag==" {
					t.Errorf("wrong indexed source on wire: path=%s body=%s", r.URL.Path, body)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"indexed-reentry\",\"status\":\"completed\",\"output\":[{\"type\":\"image_generation_call\",\"result\":\"AA==\"}]}}\n\n")
			}))
			defer upstream.Close()
			cfg := codexIdentityIntegrationConfig()
			executor := NewCodexExecutor(cfg)
			selected := codexIdentityIntegrationAuth(upstream.URL)
			selected.Metadata[config.CodexConvergenceMetadataKey] = "device"
			ctx := codexrequest.WithDeferredImageValidation(t.Context(), "Invalid request: image is required")
			req := core.Request{Model: "gpt-image-2", Payload: input.Bytes()}
			opts := codexOpenAIImageTestOptions(codexImagesEditsPath, stream)
			opts.Headers = http.Header{"Content-Type": {writer.FormDataContentType()}}
			output := codexIdentityIntegrationRun(t, executor, ctx, selected, req, opts, stream)
			if sends.Load() != 1 || !bytes.Contains(output, []byte("AA==")) {
				t.Fatalf("first device request incomplete: sends=%d output=%s", sends.Load(), output)
			}

			// Re-enter the same executor with a different credential snapshot,
			// as Manager retry paths do. This is not a simulated OAuth refresh.
			excluded := selected.Clone()
			excluded.Metadata[config.CodexConvergenceMetadataKey] = "off"
			before := helps.PayloadConfigEvaluationCount()
			var errRejected error
			if stream {
				_, errRejected = executor.ExecuteStream(ctx, excluded, req, opts)
			} else {
				_, errRejected = executor.Execute(ctx, excluded, req, opts)
			}
			var rejection interface {
				StatusCode() int
				IsRequestScoped() bool
				IsRequestStop() bool
			}
			if !errors.As(errRejected, &rejection) || errRejected.Error() != "Invalid request: image is required" || rejection.StatusCode() != http.StatusBadRequest || !rejection.IsRequestScoped() || !rejection.IsRequestStop() || sends.Load() != 1 || helps.PayloadConfigEvaluationCount() != before {
				t.Fatalf("off reentry escaped before sending: sends=%d err=%v", sends.Load(), errRejected)
			}
			output = codexIdentityIntegrationRun(t, executor, ctx, selected, req, opts, stream)
			if sends.Load() != 2 || !bytes.Contains(output, []byte("AA==")) || !bytes.Equal(req.Payload, original) || opts.Headers.Get("Content-Type") != writer.FormDataContentType() {
				t.Fatalf("next device request or immutable source changed: sends=%d output=%s", sends.Load(), output)
			}
		})
	}
}
