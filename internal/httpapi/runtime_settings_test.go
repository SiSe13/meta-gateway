package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/lan/balbo/internal/config"
	"github.com/lan/balbo/internal/runtimeconfig"
	"github.com/lan/balbo/internal/store"
)

func TestRuntimeSettingsClassifiesApplyFailuresByType(t *testing.T) {
	tests := []struct {
		name       string
		apply      func() runtimeconfig.Appliers
		configure  func(*runtimeconfig.Editable)
		wantStatus int
	}{
		{
			name: "invalid proxy is a client error",
			apply: func() runtimeconfig.Appliers {
				return runtimeconfig.Appliers{
					SetGlobalProxy: func(raw string) error {
						if raw != "" {
							return errors.New("proxy rejected by policy")
						}
						return nil
					},
				}
			},
			configure: func(values *runtimeconfig.Editable) {
				values.ProxyURL = "http://blocked.example"
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "scheduler failure is a server error even when its message says invalid",
			apply: func() runtimeconfig.Appliers {
				return runtimeconfig.Appliers{
					SetDiscoveryCron: func(expression string) error {
						if expression != "" {
							return errors.New("scheduler invalid state")
						}
						return nil
					},
				}
			},
			configure: func(values *runtimeconfig.Editable) {
				values.DiscoveryCron = "0 3 * * *"
			},
			wantStatus: http.StatusInternalServerError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, err := store.OpenTest(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })

			cfg := &config.Config{
				RetryTimes:                 2,
				Cooldown:                   15 * time.Second,
				CheckinCron:                "0 8 * * *",
				StableFirstDenominator:     25,
				StableFirstPromoteRequests: 100,
				RoutingConcurrencyLimit:    64,
				WebhookThrottleSeconds:     300,
			}
			controller := runtimeconfig.New(cfg, db.RuntimeSettings, tt.apply())
			if err := controller.Bootstrap(); err != nil {
				t.Fatal(err)
			}
			values := controller.Snapshot().Editable
			tt.configure(&values)

			body, err := json.Marshal(values)
			if err != nil {
				t.Fatal(err)
			}
			router := chi.NewRouter()
			NewRuntimeSettingsHandler(controller).Register(router)
			request := httptest.NewRequest(http.MethodPut, "/runtime-settings", strings.NewReader(string(body)))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			if response.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", response.Code, tt.wantStatus, response.Body.String())
			}
			if got := controller.Snapshot().Editable; got.ProxyURL != "" || got.DiscoveryCron != "" {
				t.Fatalf("failed update changed effective settings: proxy=%q discovery=%q", got.ProxyURL, got.DiscoveryCron)
			}
		})
	}
}
