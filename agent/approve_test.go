package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestApproved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "evim", "aglar.json")
	home := Network{GatewayMAC: "a4:2b:b0:11:22:33"}
	dorm := Network{GatewayMAC: "00:00:0c:9f:f0:86"}

	steps := []struct {
		name    string
		network Network
		answer  string
		want    bool
	}{
		{"hayır denince taranmaz", home, "hayır\n", false},
		{"boş cevap onay değildir", home, "\n", false},
		{"evet denince taranır", home, "evet\n", true},
		{"ikinci kez sorulmaz", home, "", true},
		{"başka ağ için yeniden sorulur", dorm, "", false},
	}
	for _, step := range steps {
		got, err := approved(step.network, path, strings.NewReader(step.answer))
		if err != nil || got != step.want {
			t.Fatalf("%s: %v geldi (%v)", step.name, got, err)
		}
	}
}