package main

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const maxHosts = 256 // Ev ağları küçüktür. Daha büyüğü büyük ihtimalle kurum ağıdır.

type Device struct {
	IP     netip.Addr
	MAC    string
	Name   string
	Vendor string
	Kind   string
	Ports  []int
	Self   bool
}

// Network, bilgisayarın bağlı olduğu ağdır.
type Network struct {
	Prefix     netip.Prefix // Ağ aralığı
	Self       netip.Addr   // Bu bilgisayar
	SelfMAC    string
	Gateway    netip.Addr // Modem ya da hotspot: internete açılan kapı
	GatewayMAC string
}

// Bilgisayarın internete çıktığı ağı ve o ağın modemini bulur.
func localNetwork(ctx context.Context) (Network, error) {
	// UDP'de Dial paket göndermez, sadece hangi adresten çıkılacağını seçer.
	conn, err := net.Dial("udp4", "8.8.8.8:53")
	if err != nil {
		return Network{}, errors.New("ağ bağlantısı yok")
	}
	defer conn.Close()
	network := Network{Self: conn.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap()}

	interfaces, err := net.Interfaces()
	if err != nil {
		return Network{}, err
	}
	for _, card := range interfaces {
		addrs, _ := card.Addrs()
		for _, addr := range addrs {
			prefix, err := netip.ParsePrefix(addr.String())
			if err == nil && prefix.Addr() == network.Self {
				network.Prefix = prefix.Masked()
				network.SelfMAC = card.HardwareAddr.String()
			}
		}
	}
	if !network.Prefix.IsValid() {
		return Network{}, errors.New("ağ kartı bulunamadı")
	}

	routes, err := exec.CommandContext(ctx, "route", "print", "-4").Output()
	if err != nil {
		return Network{}, errors.New("yönlendirme tablosu okunamadı: " + err.Error())
	}
	gateway, ok := parseGateway(string(routes), network.Self)
	if !ok || !network.Prefix.Contains(gateway) {
		return Network{}, errors.New("modem bulunamadı, VPN açıksa kapat")
	}
	network.Gateway = gateway

	// Modemin MAC adresini öğren: ağı tanımak için onu kullanacağız.
	wake(ctx, []netip.Addr{gateway})
	table, err := readARP(ctx, network.Prefix)
	if err != nil {
		return Network{}, err
	}
	network.GatewayMAC = table[gateway]
	if network.GatewayMAC == "" {
		return Network{}, errors.New("modem cevap vermedi")
	}
	return network, nil
}

// "route print" çıktısında internete giden satırı bulur:
// hedef 0.0.0.0, maske 0.0.0.0, modem, bu bilgisayar, öncelik
func parseGateway(output string, self netip.Addr) (netip.Addr, bool) {
	for _, line := range strings.Split(output, "\n") {
		f := strings.Fields(line)
		if len(f) >= 5 && f[0] == "0.0.0.0" && f[1] == "0.0.0.0" && f[3] == self.String() {
			if gateway, err := netip.ParseAddr(f[2]); err == nil {
				return gateway, true
			}
		}
	}
	return netip.Addr{}, false
}

func readARP(ctx context.Context, prefix netip.Prefix) (map[netip.Addr]string, error) {
	output, err := exec.CommandContext(ctx, "arp", "-a").Output()
	if err != nil {
		return nil, errors.New("arp tablosu okunamadı: " + err.Error())
	}
	return parseARP(string(output), prefix), nil
}

// Ağdaki cihazlara verilebilecek bütün adresler.
// Örnek: 192.168.1.0/24 için 192.168.1.1 ile 192.168.1.254 arası.
func hosts(network netip.Prefix) ([]netip.Addr, error) {
	size := 1 << (32 - network.Bits())
	if !network.Addr().IsPrivate() || size > maxHosts {
		return nil, errors.New("bu ağ bir ev ağına benzemiyor, taranmadı: " + network.String())
	}
	first := network.Addr().As4()
	base := binary.BigEndian.Uint32(first[:])
	var list []netip.Addr
	for i := 1; i < size-1; i++ { // İlk adres ağın, son adres yayının adresidir.
		var ip [4]byte
		binary.BigEndian.PutUint32(ip[:], base+uint32(i))
		list = append(list, netip.AddrFrom4(ip))
	}
	return list, nil
}

// Her adrese boş bir UDP paketi yollar. Cevap beklemiyoruz: paketi
// gönderebilmek için işletim sistemi ARP ile "bu IP kimde?" diye sorar
// ve cevap verenlerin MAC adresini kendi tablosuna yazar.
func wake(ctx context.Context, targets []netip.Addr) {
	for range 2 { // Uykudaki telefonlar ilk soruyu kaçırabilir.
		for _, ip := range targets {
			conn, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 9)))
			if err == nil {
				conn.Write([]byte{0})
				conn.Close()
			}
			if !sleep(ctx, 2*time.Millisecond) {
				return
			}
		}
		if !sleep(ctx, 1500*time.Millisecond) {
			return
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

var (
	ipPattern  = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)
	macPattern = regexp.MustCompile(`(?i)\b[0-9a-f]{1,2}(?:[:-][0-9a-f]{1,2}){5}\b`)
)

// "arp -a" çıktısını okur. Windows'un dili ne olursa olsun çalışsın diye
// yazılara değil, satırdaki IP ve MAC adresine bakar.
func parseARP(output string, network netip.Prefix) map[netip.Addr]string {
	table := map[netip.Addr]string{}
	for _, line := range strings.Split(output, "\n") {
		ip, err := netip.ParseAddr(ipPattern.FindString(line))
		mac := normalizeMAC(macPattern.FindString(line))
		if err == nil && mac != "" && network.Contains(ip) {
			table[ip] = mac
		}
	}
	return table
}

// Adresi "aa:bb:cc:dd:ee:ff" biçimine çevirir. Cihaza ait değilse "" döner.
func normalizeMAC(text string) string {
	parts := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return r == ':' || r == '-' })
	for i, part := range parts {
		if len(part) == 1 {
			parts[i] = "0" + part
		}
	}
	mac, err := net.ParseMAC(strings.Join(parts, ":"))
	if err != nil || mac.String() == "00:00:00:00:00:00" {
		return ""
	}
	if mac[0]&1 == 1 { // Yayın ve çoklu yayın adresleri tek bir cihaz değildir.
		return ""
	}
	return mac.String()
}

// Telefonların gizlilik için uydurduğu adres mi? İlk baytın 2. biti bunu söyler.
func isRandomMAC(mac string) bool {
	addr, err := net.ParseMAC(mac)
	return err == nil && addr[0]&2 != 0
}

// Ağı tarar ve cevap veren cihazları IP sırasıyla döner.
func scan(ctx context.Context, network Network) ([]Device, error) {
	targets, err := hosts(network.Prefix)
	if err != nil {
		return nil, err
	}
	wake(ctx, targets)
	table, err := readARP(ctx, network.Prefix)
	if err != nil {
		return nil, err
	}

	devices := []Device{{IP: network.Self, MAC: network.SelfMAC, Self: true}}
	for ip, mac := range table {
		if ip != network.Self {
			devices = append(devices, Device{IP: ip, MAC: mac})
		}
	}
	lookupNames(ctx, devices)
	probePorts(ctx, devices)
	for i := range devices {
		devices[i].Vendor = vendorOf(devices[i].MAC)
		devices[i].Kind = guessKind(devices[i], network.Gateway)
	}
	slices.SortFunc(devices, func(a, b Device) int { return a.IP.Compare(b.IP) })
	return devices, nil
}

// Cihazların adını modeme sorar. Hepsini aynı anda sorar, yoksa dakikalar sürerdi.
func lookupNames(ctx context.Context, devices []Device) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := range devices {
		wg.Add(1)
		go func() {
			defer wg.Done()
			names, err := net.DefaultResolver.LookupAddr(ctx, devices[i].IP.String())
			if err == nil && len(names) > 0 {
				devices[i].Name = strings.TrimSuffix(names[0], ".")
			}
		}()
	}
	wg.Wait()
}