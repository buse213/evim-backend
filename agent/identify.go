package main

import (
	"context"
	_ "embed"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// IEEE'nin marka listesi. Her satır: MAC'in ilk 6 hanesi, sekme, marka.
//
//go:embed oui.txt
var ouiList string

var vendors = sync.OnceValue(func() map[string]string {
	list := map[string]string{}
	for line := range strings.Lines(ouiList) {
		if prefix, name, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok {
			list[prefix] = name
		}
	}
	return list
})

// MAC adresinin ilk yarısı üreticiye aittir.
func vendorOf(mac string) string {
	if isRandomMAC(mac) {
		return ""
	}
	prefix := strings.ReplaceAll(mac, ":", "")
	if len(prefix) != 12 {
		return ""
	}
	return vendors()[prefix[:6]]
}

// Cihazın türünü ele veren portlar.
var knownPorts = []int{22, 80, 443, 445, 515, 554, 631, 3389, 8009, 9100, 62078}

// Her cihazda bu portlar açık mı diye bakar. Sadece kapıyı çalar:
// bağlantı kurulunca hiçbir şey göndermeden kapatır.
func probePorts(ctx context.Context, devices []Device) {
	var wg sync.WaitGroup
	var mu sync.Mutex
	limit := make(chan struct{}, 64) // Aynı anda en fazla 64 deneme.
	dialer := net.Dialer{Timeout: 800 * time.Millisecond}
	for i := range devices {
		if devices[i].Self {
			continue
		}
		for _, port := range knownPorts {
			wg.Add(1)
			go func() {
				defer wg.Done()
				limit <- struct{}{}
				defer func() { <-limit }()
				address := net.JoinHostPort(devices[i].IP.String(), strconv.Itoa(port))
				conn, err := dialer.DialContext(ctx, "tcp4", address)
				if err != nil {
					return
				}
				conn.Close()
				mu.Lock()
				devices[i].Ports = append(devices[i].Ports, port)
				mu.Unlock()
			}()
		}
	}
	wg.Wait()
	for i := range devices {
		slices.Sort(devices[i].Ports)
	}
}

// Elimizdeki ipuçlarından cihazın türünü tahmin eder. Kesin bilgi değildir.
func guessKind(device Device, gateway netip.Addr) string {
	open := func(ports ...int) bool {
		return slices.ContainsFunc(ports, func(p int) bool { return slices.Contains(device.Ports, p) })
	}
	vendor := strings.ToLower(device.Vendor)
	switch {
	case device.Self:
		return "bu bilgisayar"
	case device.IP == gateway:
		return "modem / hotspot"
	case open(9100, 515, 631):
		return "yazıcı"
	case open(8009):
		return "Android TV / Chromecast"
	case open(62078):
		return "iPhone / iPad"
	case open(554):
		return "kamera?"
	case open(445, 3389):
		return "Windows bilgisayar"
	case strings.Contains(vendor, "espressif") || strings.Contains(vendor, "tuya"):
		return "akıllı ev cihazı"
	case open(22):
		return "Linux cihaz?"
	case isRandomMAC(device.MAC):
		return "telefon ya da tablet?"
	}
	return "-"
}