package handlers

import (
	"context"
	"net/http"
	"testing"

	codexrequest "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/request"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestIndexedImagesCannotBypassValidationThroughPluginRoute(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, deferred := range []bool{false, true} {
			name := "http/standard"
			if stream {
				name = "stream/standard"
			}
			if deferred {
				name += "/indexed"
			}
			t.Run(name, func(t *testing.T) {
				host := &handlerDirectExecutorInterceptorHost{}
				host.hasRouters = true
				host.route = func(context.Context, pluginapi.ModelRouteRequest) (pluginapi.ModelRouteResponse, bool) {
					return pluginapi.ModelRouteResponse{Handled: true, TargetKind: pluginapi.ModelRouteTargetExecutor, Target: "indexed-plugin"}, true
				}
				handler := NewBaseAPIHandlers(&sdkconfig.SDKConfig{}, nil)
				handler.SetPluginHost(host)
				ctx := t.Context()
				if deferred {
					ctx = codexrequest.WithDeferredImageValidation(ctx, "Invalid request: image is required")
				}
				var errMsg *interfaces.ErrorMessage
				if stream {
					data, _, errs := handler.ExecuteImageStreamWithAuthManager(ctx, "openai-image", "gpt-image-2", []byte(`{"prompt":"edit"}`), "")
					for data != nil || errs != nil {
						select {
						case _, ok := <-data:
							if !ok {
								data = nil
							}
						case err, ok := <-errs:
							if !ok {
								errs = nil
							} else {
								errMsg = err
							}
						}
					}
				} else {
					_, _, errMsg = handler.ExecuteImageWithAuthManager(ctx, "openai-image", "gpt-image-2", []byte(`{"prompt":"edit"}`), "")
				}
				if !host.called {
					t.Fatal("the model router was not exercised")
				}
				if deferred {
					if errMsg == nil || errMsg.StatusCode != http.StatusBadRequest || errMsg.Error == nil || errMsg.Error.Error() != "Invalid request: image is required" || host.lastPluginID != "" || host.afterAuthCalled {
						t.Fatalf("indexed input escaped plugin route: error=%+v plugin=%q interceptor=%t", errMsg, host.lastPluginID, host.afterAuthCalled)
					}
				} else if errMsg != nil || host.lastPluginID != "indexed-plugin" || !host.afterAuthCalled {
					t.Fatalf("ordinary plugin route changed: error=%+v plugin=%q interceptor=%t", errMsg, host.lastPluginID, host.afterAuthCalled)
				}
			})
		}
	}
}
