// SPDX-License-Identifier: AGPL-3.0-only

package modules_test

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/pulseward/pulseward/apps/server/kernel"
	errorsmodule "github.com/pulseward/pulseward/apps/server/modules/errors"
	"github.com/pulseward/pulseward/apps/server/modules/observe"
	"github.com/pulseward/pulseward/apps/server/modules/security"
	"github.com/pulseward/pulseward/apps/server/modules/uptime"
)

// Every product module tests itself against the real core; this only proves they register together
// (ServeMux panics on overlapping patterns, the router on unregistered permissions).

type fakeCore struct{}

func (fakeCore) Authenticate(*http.Request) (kernel.Principal, error) {
	return kernel.Principal{}, kernel.ErrUnauthenticated
}

func (fakeCore) ResolveKey(context.Context, string, kernel.KeyKind, string) (kernel.Principal, kernel.Org, kernel.Project, error) {
	return kernel.Principal{}, kernel.Org{}, kernel.Project{}, kernel.ErrUnauthenticated
}

func (fakeCore) Org(context.Context, string) (kernel.Org, error) {
	return kernel.Org{}, kernel.ErrNotFound
}
func (fakeCore) Project(context.Context, kernel.Org, string) (kernel.Project, error) {
	return kernel.Project{}, kernel.ErrNotFound
}
func (fakeCore) UserCan(context.Context, string, string, kernel.Org, *kernel.Project) (bool, error) {
	return false, nil
}

func (fakeCore) Can(context.Context, kernel.Principal, string, kernel.Org, *kernel.Project) (bool, error) {
	return false, nil
}
func (fakeCore) ProjectsWith(context.Context, kernel.Principal, string, kernel.Org) ([]kernel.Project, error) {
	return nil, nil
}
func (fakeCore) InvitationEmail(context.Context, string) (string, error) {
	return "", kernel.ErrNotFound
}

func TestModulesRegisterTogether(t *testing.T) {
	deps := kernel.Deps{Log: slog.New(slog.DiscardHandler), Notify: kernel.NopNotifier{}}
	p := kernel.NewPlatform(deps, http.NewServeMux())
	p.SetCore(fakeCore{}, fakeCore{}, fakeCore{})
	if err := p.Add(errorsmodule.New(deps), observe.New(deps), security.New(deps), uptime.New(deps)); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(); err != nil {
		t.Fatal(err)
	}
}
