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
		t.Fatalf("standaarden: %+v", c)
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
	_, err := loadConfig(env(map[string]string{"YOMI_CONNECT_TRUSTED_PROXIES": "geen-cidr"}))
	if err == nil {
		t.Fatal("verwachtte fout")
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
			t.Fatalf("%v: fout = %v", m, err)
		}
	}
	c, err := loadConfig(env(map[string]string{"YOMI_DNS": "cloudflare", "CLOUDFLARE_API_TOKEN": "t", "CLOUDFLARE_ZONE_ID": "z"}))
	if err != nil || c.CloudflareToken != "t" || c.CloudflareZoneID != "z" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestLoadConfigUnknownDNS(t *testing.T) {
	if _, err := loadConfig(env(map[string]string{"YOMI_DNS": "route53"})); err == nil {
		t.Fatal("verwachtte fout")
	}
}

func TestLoadConfigTrimsTMDBKey(t *testing.T) {
	c, err := loadConfig(env(map[string]string{"TMDB_KEY": "  sleutel\n"}))
	if err != nil || c.TMDBKey != "sleutel" {
		t.Fatalf("TMDBKey = %q, %v", c.TMDBKey, err)
	}
}
