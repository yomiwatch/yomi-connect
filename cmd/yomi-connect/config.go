package main

import (
	"fmt"
	"net/netip"
	"net/url"
	"strings"
)

type config struct {
	Addr             string
	DB               string
	Zone             string
	Origins          []string
	TrustedProxies   []netip.Prefix
	DNS              string
	CloudflareToken  string
	CloudflareZoneID string
	PowerDNSURL      string
	PowerDNSAPIKey   string
	PowerDNSServerID string
	TMDBKey          string
}

func loadConfig(getenv func(string) string) (config, error) {
	def := func(key, d string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return d
	}
	c := config{
		Addr:             def("YOMI_CONNECT_ADDR", ":8080"),
		DB:               def("YOMI_CONNECT_DB", "yomi-connect.db"),
		Zone:             def("YOMI_CONNECT_ZONE", "s.yomi.watch"),
		DNS:              def("YOMI_DNS", "memory"),
		CloudflareToken:  strings.TrimSpace(getenv("CLOUDFLARE_API_TOKEN")),
		CloudflareZoneID: strings.TrimSpace(getenv("CLOUDFLARE_ZONE_ID")),
		PowerDNSURL:      def("POWERDNS_URL", "http://127.0.0.1:8081"),
		PowerDNSAPIKey:   strings.TrimSpace(getenv("POWERDNS_API_KEY")),
		PowerDNSServerID: def("POWERDNS_SERVER_ID", "localhost"),
		TMDBKey:          strings.TrimSpace(getenv("TMDB_KEY")),
	}
	c.Origins = splitList(def("YOMI_CONNECT_ORIGINS", "*"))
	for _, s := range splitList(def("YOMI_CONNECT_TRUSTED_PROXIES", "127.0.0.0/8,::1/128")) {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return config{}, fmt.Errorf("YOMI_CONNECT_TRUSTED_PROXIES: invalid CIDR %q", s)
		}
		c.TrustedProxies = append(c.TrustedProxies, p)
	}
	switch c.DNS {
	case "memory":
	case "cloudflare":
		if c.CloudflareToken == "" || c.CloudflareZoneID == "" {
			return config{}, fmt.Errorf("YOMI_DNS=cloudflare requires CLOUDFLARE_API_TOKEN and CLOUDFLARE_ZONE_ID")
		}
	case "powerdns":
		if c.PowerDNSAPIKey == "" {
			return config{}, fmt.Errorf("YOMI_DNS=powerdns requires POWERDNS_API_KEY")
		}
		if u, err := url.Parse(c.PowerDNSURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return config{}, fmt.Errorf("POWERDNS_URL: invalid URL %q (expected e.g. http://127.0.0.1:8081)", c.PowerDNSURL)
		}
	default:
		return config{}, fmt.Errorf("YOMI_DNS: unknown value %q (choose memory, cloudflare or powerdns)", c.DNS)
	}
	return c, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
