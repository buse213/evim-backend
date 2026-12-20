// Ev ağındaki cihazları bulur. Sadece kendi ağında kullan.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"
)

func main() {
	log.SetFlags(0)
	if err := run(); err != nil {
		log.Fatal("HATA: ", err)
	}
}

func run() error {
	ctx := context.Background()
	network, err := localNetwork(ctx)
	if err != nil {
		return err
	}
	path, err := approvalsPath()
	if err != nil {
		return err
	}
	ok, err := approved(network, path, os.Stdin)
	if err != nil {
		return err
	}
	if !ok {
		fmt.Println("Tarama yapılmadı.")
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	fmt.Println("Ağ taranıyor, birkaç saniye sürer...")
	start := time.Now()
	devices, err := scan(ctx, network)
	if err != nil {
		return err
	}

	fmt.Printf("\nAğ: %s, %d cihaz (%.1f saniye)\n\n", network.Prefix, len(devices), time.Since(start).Seconds())
	fmt.Printf("%-16s %-18s %-18s %-24s %s\n", "IP", "MAC", "AD", "MARKA", "TÜR (tahmin)")
	for _, d := range devices {
		vendor := d.Vendor
		if isRandomMAC(d.MAC) {
			vendor = "gizli (rastgele MAC)"
		}
		fmt.Printf("%-16s %-18s %-18s %-24s %s\n", d.IP, d.MAC, short(d.Name, 18), short(vendor, 24), d.Kind)
	}
	return nil
}

// Uzun yazıyı tabloya sığacak kadar kısaltır.
func short(text string, max int) string {
	if text == "" {
		return "-"
	}
	letters := []rune(text)
	if len(letters) > max {
		return string(letters[:max-1]) + "…"
	}
	return text
}