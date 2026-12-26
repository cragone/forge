package main

// Validation of webhook settings at the API boundary. Nothing here reaches a
// shell. URLs, event names and globs are checked before they are stored.

import (
	"errors"
	"net"
	"net/url"
	"path"
	"strings"
)

const (
	maxHooksPerRepo = 20
	maxHookURL      = 2048
	maxHookItems    = 10
	maxHookItemLen  = 200
)

// webhookInput is the create and update body. Omitted fields are left alone on update.
type webhookInput struct {
	URL      *string   `json:"url"`
	Events   *[]string `json:"events"`
	Branches *[]string `json:"branches"`
	Paths    *[]string `json:"paths"`
	Active   *bool     `json:"active"`
}

// parseAllowedNets reads FORGE_WEBHOOK_ALLOWED_NETS: CIDRs separated by commas
// or spaces. An empty value allows no private network.
func parseAllowedNets(v string) ([]*net.IPNet, error) {
	var nets []*net.IPNet
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' }) {
		_, n, err := net.ParseCIDR(f)
		if err != nil {
			return nil, errors.New("FORGE_WEBHOOK_ALLOWED_NETS holds an invalid CIDR")
		}
		nets = append(nets, n)
	}
	return nets, nil
}

// checkHookURL accepts https URLs, and http only for hosts inside the allowed
// networks. Credentials in the URL are refused.
func checkHookURL(raw string, nets []*net.IPNet) error {
	if raw == "" || len(raw) > maxHookURL {
		return errors.New("invalid url")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return errors.New("invalid url")
	}
	if u.User != nil {
		return errors.New("url must not contain credentials")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if len(nets) > 0 && hostInNets(u.Hostname(), nets) {
			return nil
		}
		return errors.New("only https urls are accepted, or http to an allowed network")
	}
	return errors.New("invalid url")
}

// hostInNets reports whether every address of host is in one of nets.
func hostInNets(host string, nets []*net.IPNet) bool {
	ips := []net.IP{net.ParseIP(host)}
	if ips[0] == nil {
		resolved, err := net.LookupIP(host)
		if err != nil || len(resolved) == 0 {
			return false
		}
		ips = resolved
	}
	for _, ip := range ips {
		in := false
		for _, n := range nets {
			if n.Contains(ip) {
				in = true
				break
			}
		}
		if !in {
			return false
		}
	}
	return true
}

// normalizeEvents checks event names against the feed's types and removes duplicates.
func normalizeEvents(in []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, e := range in {
		e = strings.TrimSpace(e)
		if !feedEventTypes[e] {
			return nil, errors.New("unknown event type: " + e)
		}
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("events must name at least one event type")
	}
	return out, nil
}

// normalizeGlobs checks branch or path patterns (path.Match syntax).
func normalizeGlobs(in []string) ([]string, error) {
	if len(in) > maxHookItems {
		return nil, errors.New("too many filter patterns")
	}
	out := []string{}
	for _, g := range in {
		g = strings.TrimSpace(g)
		if g == "" || len(g) > maxHookItemLen || strings.ContainsAny(g, ",\n") {
			return nil, errors.New("invalid filter pattern")
		}
		if _, err := path.Match(g, ""); err != nil {
			return nil, errors.New("invalid filter pattern")
		}
		out = append(out, g)
	}
	return out, nil
}

// splitList reads a comma-separated column back into a list, never nil.
func splitList(v string) []string {
	if v == "" {
		return []string{}
	}
	return strings.Split(v, ",")
}
