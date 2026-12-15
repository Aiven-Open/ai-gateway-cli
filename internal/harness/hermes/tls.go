// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package hermes

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// siblingTLS refuses an entry beside providers.aiven that serves the gateway's endpoint with certificate
// verification off. Hermes reads TLS settings from the first entry whose route matches, and its order decides
// which, so every matching entry has to keep verification on.
func siblingTLS(n native, baseURL string) error {
	want := normalizeRoute(baseURL + "/v1")
	for _, key := range slices.Sorted(maps.Keys(n.providers)) {
		if key == "aiven" {
			continue
		}
		other := n.providers[key]
		entry, _ := other.(map[string]any)
		if err := insecureTLS(n.path, "providers."+key, entry, want); err != nil {
			return err
		}
	}
	for _, other := range n.customProviders {
		entry, _ := other.(map[string]any)
		if err := insecureTLS(n.path, "a custom_providers entry", entry, want); err != nil {
			return err
		}
	}
	return nil
}

// insecureTLS refuses entry when it serves want with ssl_verify set to anything but boolean true.
func insecureTLS(path, where string, entry map[string]any, want string) error {
	if entry == nil || want == "" || routeOf(entry) != want {
		return nil
	}
	if verify, present := entry["ssl_verify"]; present && verify != true {
		return fmt.Errorf(
			"%s: %s sets ssl_verify to something other than true on the gateway endpoint; "+
				"Hermes would not verify its certificate; set it to true or remove it, then retry",
			path,
			where,
		)
	}
	return nil
}

// normalizeRoute canonicalizes an endpoint the way Hermes's route identity does, so spellings of one endpoint
// compare equal: scheme and host case, a scheme's default port and a trailing slash carry no meaning, and a
// fragment is dropped.
func normalizeRoute(raw string) string {
	if raw == "" {
		return ""
	}
	for _, r := range raw {
		if r <= ' ' {
			return raw
		}
	}
	hadQuery := strings.Contains(strings.SplitN(raw, "#", 2)[0], "?")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return raw
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if strings.HasPrefix(u.Host, "[") || strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" {
		number, err := strconv.Atoi(port)
		defaultPort := scheme == "http" && number == 80 || scheme == "https" && number == 443
		if err == nil && !defaultPort {
			host += ":" + strconv.Itoa(number)
		}
	}
	if u.User != nil {
		host = u.User.String() + "@" + host
	}
	path := u.EscapedPath()
	if strings.HasSuffix(path, "/") && !hadQuery {
		path = strings.TrimSuffix(path, "/")
	}
	out := scheme + "://" + host + path
	switch {
	case u.RawQuery != "":
		out += "?" + u.RawQuery
	case hadQuery:
		out += "?"
	}
	return out
}

// routeOf is the first of base_url, url and api that names a usable endpoint, as Hermes skips the fields that do
// not, in route identity form.
func routeOf(entry map[string]any) string {
	for _, field := range []string{"base_url", "url", "api"} {
		raw, ok := entry[field].(string)
		if !ok {
			continue
		}
		route := normalizeRoute(strings.TrimSpace(raw))
		if u, err := url.Parse(route); err == nil && u.Scheme != "" && u.Hostname() != "" {
			return route
		}
	}
	return ""
}
