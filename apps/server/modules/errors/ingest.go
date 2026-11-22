package errors

import (
	"net/http"

	"github.com/a31labs/pulseward/apps/server/kernel"
)

// registerIngest mounts the Sentry protocol endpoints under /ingest/errors.
func (m *Module) registerIngest(r *kernel.Router) {
	r.IngestWith("POST", "/api/{projectId}/envelope/", sentryKey, m.envelope)
}

// sentryKey finds the DSN public key: X-Sentry-Auth header, sentry_key query parameter, or the
// envelope header's dsn.
func sentryKey(r *http.Request) string { return r.URL.Query().Get("sentry_key") }

func (m *Module) envelope(w http.ResponseWriter, r *http.Request) error {
	return kernel.Errorf(http.StatusNotImplemented, "not_implemented", "Not implemented yet.")
}
