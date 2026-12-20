package main

import (
	"net/netip"
	"testing"
)

func TestHosts(t *testing.T) {
	list, err := hosts(netip.MustParsePrefix("192.168.1.0/24"))
	if err != nil || len(list) != 254 {
		t.Fatalf("254 adres bekleniyordu, %d geldi (%v)", len(list), err)
	}
	if list[0].String() != "192.168.1.1" || list[253].String() != "192.168.1.254" {
		t.Fatalf("yanlış aralık: %s - %s", list[0], list[253])
	}
	for _, network := range []string{"10.0.0.0/8", "172.16.0.0/16", "192.168.0.0/23", "8.8.8.0/24"} {
		if _, err := hosts(netip.MustParsePrefix(network)); err == nil {
			t.Errorf("%s ev ağı değil, taranmamalıydı", network)
		}
	}
}

func TestParseARP(t *testing.T) {
	output := `
Arabirim: 192.168.1.20 --- 0x7
  Internet Adresi       Fiziksel Adres        Tür
  192.168.1.1           A4-2B-B0-11-22-33     dinamik
  192.168.1.35          da-a1-19-44-55-66     dinamik
  192.168.1.40          00-00-00-00-00-00     geçersiz
  192.168.1.255         ff-ff-ff-ff-ff-ff     statik
  224.0.0.22            01-00-5e-00-00-16     statik

Interface: 172.17.0.1 --- 0x9
  172.17.0.2            02-42-ac-11-00-02     dynamic
`
	table := parseARP(output, netip.MustParsePrefix("192.168.1.0/24"))
	if len(table) != 2 {
		t.Fatalf("2 cihaz bekleniyordu: %v", table)
	}
	if got := table[netip.MustParseAddr("192.168.1.1")]; got != "a4:2b:b0:11:22:33" {
		t.Errorf("yanlış MAC: %q", got)
	}
}

func TestIsRandomMAC(t *testing.T) {
	if isRandomMAC("a4:2b:b0:11:22:33") {
		t.Error("fabrika adresi rastgele sanıldı")
	}
	if !isRandomMAC("da:a1:19:44:55:66") {
		t.Error("rastgele adres fark edilmedi")
	}
}

func TestParseGateway(t *testing.T) {
	output := `
IPv4 Yol Tablosu
Ağ Hedefi        Ağ Maskesi          Ağ Geçidi       Arabirim   Ölçüt
          0.0.0.0          0.0.0.0       172.17.0.9       172.17.0.1     25
          0.0.0.0          0.0.0.0      192.168.1.1     192.168.1.20     55
        127.0.0.0        255.0.0.0         On-link         127.0.0.1    331
`
	got, ok := parseGateway(output, netip.MustParseAddr("192.168.1.20"))
	if !ok || got.String() != "192.168.1.1" {
		t.Fatalf("modem 192.168.1.1 olmalıydı: %v", got)
	}
}

func TestVendorOf(t *testing.T) {
	tests := map[string]string{
		"00:00:0c:01:02:03": "Cisco Systems, Inc",
		"da:a1:19:44:55:66": "", // Rastgele adresin markası olmaz.
		"bozuk":             "",
	}
	for mac, want := range tests {
		if got := vendorOf(mac); got != want {
			t.Errorf("%s için %q bekleniyordu, %q geldi", mac, want, got)
		}
	}
}

func TestGuessKind(t *testing.T) {
	gateway := netip.MustParseAddr("192.168.1.1")
	other := netip.MustParseAddr("192.168.1.50")
	tests := []struct {
		device Device
		want   string
	}{
		{Device{IP: gateway, Ports: []int{80}}, "modem / hotspot"},
		{Device{IP: other, Ports: []int{80, 9100}}, "yazıcı"},
		{Device{IP: other, MAC: "da:a1:19:44:55:66"}, "telefon ya da tablet?"},
		{Device{IP: other, MAC: "a4:2b:b0:11:22:33"}, "-"},
	}
	for _, test := range tests {
		if got := guessKind(test.device, gateway); got != test.want {
			t.Errorf("%+v için %q bekleniyordu, %q geldi", test.device, test.want, got)
		}
	}
}