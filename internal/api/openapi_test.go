package api

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"binance-trader/internal/control"
	"github.com/labstack/echo/v4"
	"gopkg.in/yaml.v3"
)

// Compare both directions so removing a handler also retires its documentation.
func TestOpenAPIRoutes(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]struct {
			Responses map[string]any
		}
	}
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	srv, _, _ := newTestServer(t)
	// The server registers these routes even when the notification store is unavailable.
	srv.SetNotifications(nil)
	srv.SetControl(new(control.Store), false)
	param := regexp.MustCompile(`:([a-zA-Z0-9_]+)`)
	for _, route := range srv.Echo().Routes() {
		if route.Method == echo.RouteNotFound {
			continue
		} // Echo group fallback, not an HTTP operation
		path := param.ReplaceAllString(route.Path, "{$1}")
		method := strings.ToLower(route.Method)
		if len(spec.Paths[path][method].Responses) == 0 {
			t.Errorf("missing OpenAPI operation or responses for %s %s", route.Method, path)
		}
		delete(spec.Paths[path], method)
	}
	for path, ops := range spec.Paths {
		for method := range ops {
			if method != "parameters" && !strings.HasPrefix(method, "x-") {
				t.Errorf("obsolete OpenAPI operation %s %s", method, path)
			}
		}
	}
}

func TestOpenAPISettingsRequiredFields(t *testing.T) {
	type section struct {
		Required   []string
		Properties map[string]any
	}
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string
				Properties map[string]section
			}
		}
	}
	data, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	cfg := spec.Components.Schemas["Config"]
	if len(cfg.Required) != len(settingsFields) {
		t.Fatal(cfg.Required)
	}
	for name, keys := range settingsFields {
		part := cfg.Properties[name]
		if !slices.Contains(cfg.Required, name) || len(keys) != len(part.Required) {
			t.Fatal(name, part.Required)
		}
		for _, key := range keys {
			if !slices.Contains(part.Required, key) || part.Properties[key] == nil {
				t.Errorf("missing required property %s.%s", name, key)
			}
		}
	}
}
