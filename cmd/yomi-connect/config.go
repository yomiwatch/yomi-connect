package main

import (
	"fmt"
	"net/netip"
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
		TMDBKey:          strings.TrimSpace(getenv("TMDB_KEY")),
	}
	c.Origins = splitList(def("YOMI_CONNECT_ORIGINS", "*"))
	for _, s := range splitList(def("YOMI_CONNECT_TRUSTED_PROXIES", "127.0.0.0/8,::1/128")) {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return config{}, fmt.Errorf("YOMI_CONNECT_TRUSTED_PROXIES: ongeldige CIDR %q", s)
		}
		c.TrustedProxies = append(c.TrustedProxies, p)
	}
	switch c.DNS {
	case "memory":
	case "cloudflare":
		if c.CloudflareToken == "" || c.CloudflareZoneID == "" {
			return config{}, fmt.Errorf("YOMI_DNS=cloudflare vereist CLOUDFLARE_API_TOKEN en CLOUDFLARE_ZONE_ID")
		}
	default:
		return config{}, fmt.Errorf("YOMI_DNS: onbekende waarde %q (kies memory of cloudflare)", c.DNS)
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
