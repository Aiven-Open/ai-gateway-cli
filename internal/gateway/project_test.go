// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package gateway_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aiven-open/ai-gateway-cli/internal/gateway"
	"github.com/aiven-open/ai-gateway-cli/internal/models"
)

const project = "0f8fad5b-d9cb-469f-a165-70867728950e"

// Models and Probe send the project selector when one is set, and no selector otherwise.
func TestRequestsSendTheProjectOnlyWhenSet(t *testing.T) {
	t.Parallel()
	for _, set := range []string{project, ""} {
		var mu sync.Mutex
		var got []string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got = append(got, r.Method+" "+r.URL.Path+" "+r.Header.Get(gateway.ProjectHeader))
			_, present := r.Header[http.CanonicalHeaderKey(gateway.ProjectHeader)]
			if present && set == "" {
				got = append(got, "selector sent while unset")
			}
			mu.Unlock()
			if r.Method == http.MethodGet {
				_, _ = w.Write(
					[]byte(`{"object":"list","data":[{"id":"m","object":"model","created":0,"owned_by":"x"}]}`),
				)
				return
			}
			_, _ = w.Write([]byte(`{"id":"synthetic","choices":[]}`))
		}))
		c := gateway.Client{HTTP: srv.Client(), BaseURL: srv.URL, Project: set}
		if _, err := c.Models(t.Context(), "sk-secret"); err != nil {
			t.Fatalf("project %q: Models: %v", set, err)
		}
		if _, err := c.Probe(t.Context(), "sk-secret", "m", models.ChatCompletions); err != nil {
			t.Fatalf("project %q: Probe: %v", set, err)
		}
		srv.Close()
		want := []string{"GET /v1/models " + set, "POST /v1/chat/completions " + set}
		if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
			t.Errorf("project %q: requests = %q, want %q", set, got, want)
		}
	}
}

// A project that is not a UUID could carry header syntax or a pasted credential; no request is sent with it.
func TestRequestsRefuseAProjectThatIsNotAUUID(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewTLSServer(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }),
	)
	defer srv.Close()
	for _, bad := range []string{"not-a-uuid", project + "\r\nX-Other: 1", project + " ", "sk-pasted-key-1234"} {
		c := gateway.Client{HTTP: srv.Client(), BaseURL: srv.URL, Project: bad}
		if _, err := c.Models(t.Context(), "sk-secret"); err == nil {
			t.Errorf("Models with project %q: want an error", bad)
		}
		if _, err := c.Probe(t.Context(), "sk-secret", "m", models.ChatCompletions); err == nil {
			t.Errorf("Probe with project %q: want an error", bad)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("server received %d requests, want 0", hits.Load())
	}
	if gateway.ValidProject("") || !gateway.ValidProject(project) {
		t.Fatal("ValidProject accepts only a UUID")
	}
}

// A redirect is refused with a project set too, so neither the token nor the selector reaches another host.
func TestRedirectIsNotFollowedWithAProject(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer other.Close()
	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	hc := redirector.Client()
	// The redirect target's certificate is trusted, so only the redirect policy can stop the request.
	hc.Transport = other.Client().Transport
	c := gateway.Client{HTTP: hc, BaseURL: redirector.URL, Project: project}
	for name, call := range map[string]func() error{
		"Models": func() error { _, err := c.Models(t.Context(), "sk-secret"); return err },
		"Probe": func() error {
			_, err := c.Probe(t.Context(), "sk-secret", "m", models.ChatCompletions)
			return err
		},
	} {
		var httpErr *gateway.HTTPError
		if err := call(); !errors.As(err, &httpErr) || httpErr.Status != http.StatusTemporaryRedirect {
			t.Errorf("%s: err = %v, want HTTPError 307", name, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("redirect target received %d requests, want 0", hits.Load())
	}
}
