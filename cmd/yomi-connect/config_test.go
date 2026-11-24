package main

import (
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadConfigDefaults(t *testing.T) {
	c, err := loadConfig(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != ":8080" || c.DB != "yomi-connect.db" || c.Zone != "s.yomi.watch" || c.DNS != "memory" {
		t.Fatalf("defaults: %+v", c)
	}
	if len(c.Origins) != 1 || c.Origins[0] != "*" {
		t.Fatalf("origins: %v", c.Origins)
	}
	if len(c.TrustedProxies) != 2 || c.TrustedProxies[0].String() != "127.0.0.0/8" || c.TrustedProxies[1].String() != "::1/128" {
		t.Fatalf("proxies: %v", c.TrustedProxies)
	}
}

func TestLoadConfigLists(t *testing.T) {
	c, err := loadConfig(env(map[string]string{
		"YOMI_CONNECT_ORIGINS":         "https://a.nl, https://b.nl",
		"YOMI_CONNECT_TRUSTED_PROXIES": "172.30.0.0/24, 10.0.0.0/8",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Origins) != 2 || c.Origins[1] != "https://b.nl" {
		t.Fatalf("origins: %v", c.Origins)
	}
	if len(c.TrustedProxies) != 2 || c.TrustedProxies[0].String() != "172.30.0.0/24" {
		t.Fatalf("proxies: %v", c.TrustedProxies)
	}
}

func TestLoadConfigInvalidCIDR(t *testing.T) {
	_, err := loadConfig(env(map[string]string{"YOMI_CONNECT_TRUSTED_PROXIES": "not-a-cidr"}))
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestLoadConfigCloudflare(t *testing.T) {
	for _, m := range []map[string]string{
		{"YOMI_DNS": "cloudflare"},
		{"YOMI_DNS": "cloudflare", "CLOUDFLARE_API_TOKEN": "t"},
		{"YOMI_DNS": "cloudflare", "CLOUDFLARE_ZONE_ID": "z"},
	} {
		_, err := loadConfig(env(m))
		if err == nil || !strings.Contains(err.Error(), "CLOUDFLARE") {
			t.Fatalf("%v: err = %v", m, err)
		}
	}
	c, err := loadConfig(env(map[string]string{"YOMI_DNS": "cloudflare", "CLOUDFLARE_API_TOKEN": "t", "CLOUDFLARE_ZONE_ID": "z"}))
	if err != nil || c.CloudflareToken != "t" || c.CloudflareZoneID != "z" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestLoadConfigUnknownDNS(t *testing.T) {
	if _, err := loadConfig(env(map[string]string{"YOMI_DNS": "route53"})); err == nil {
		t.Fatal("expected error")
	}
}

func TestLoadConfigTrimsTMDBKey(t *testing.T) {
	c, err := loadConfig(env(map[string]string{"TMDB_KEY": "  key\n"}))
	if err != nil || c.TMDBKey != "key" {
		t.Fatalf("TMDBKey = %q, %v", c.TMDBKey, err)
	}
}

func TestLoadConfigPowerDNS(t *testing.T) {
	_, err := loadConfig(env(map[string]string{"YOMI_DNS": "powerdns"}))
	if err == nil || !strings.Contains(err.Error(), "POWERDNS_API_KEY") {
		t.Fatalf("missing key: err = %v", err)
	}
	c, err := loadConfig(env(map[string]string{"YOMI_DNS": "powerdns", "POWERDNS_API_KEY": " k\n"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.PowerDNSAPIKey != "k" || c.PowerDNSURL != "http://127.0.0.1:8081" || c.PowerDNSServerID != "localhost" {
		t.Fatalf("defaults: %+v", c)
	}
	c, err = loadConfig(env(map[string]string{
		"YOMI_DNS": "powerdns", "POWERDNS_API_KEY": "k",
		"POWERDNS_URL": "https://pdns.example:8443/", "POWERDNS_SERVER_ID": "other",
	}))
	if err != nil || c.PowerDNSURL != "https://pdns.example:8443/" || c.PowerDNSServerID != "other" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestLoadConfigPowerDNSInvalidURL(t *testing.T) {
	for _, u := range []string{"127.0.0.1:8081", "ftp://x", "http://"} {
		_, err := loadConfig(env(map[string]string{"YOMI_DNS": "powerdns", "POWERDNS_API_KEY": "k", "POWERDNS_URL": u}))
		if err == nil || !strings.Contains(err.Error(), "POWERDNS_URL") {
			t.Fatalf("%q: err = %v", u, err)
		}
	}
}

func TestLoadConfigUnknownDNSListsChoices(t *testing.T) {
	_, err := loadConfig(env(map[string]string{"YOMI_DNS": "route53"}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, s := range []string{"memory", "cloudflare", "powerdns"} {
		if !strings.Contains(err.Error(), s) {
			t.Fatalf("error %q does not list %s", err, s)
		}
	}
}
