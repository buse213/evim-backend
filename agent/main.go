// Ev ağındaki cihazları bulur. Sadece kendi ağında kullan.
//
//	go run ./agent              ağı bir kez tarar, ekrana yazar
//	go run ./agent bagla KOD    bu bilgisayarı uygulamadaki eve bağlar
//	go run ./agent izle         düzenli tarar, uygulamaya gönderir
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"time"
)

func main() {
	log.SetFlags(0)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	var err error
	args := os.Args[1:]
	switch {
	case len(args) == 0:
		err = printDevices(ctx)
	case len(args) == 2 && args[0] == "bagla":
		if err = pair(ctx, args[1]); err == nil {
			fmt.Println("Bağlandı! Şimdi: go run ./agent izle")
		}
	case len(args) == 1 && args[0] == "izle":
		err = watch(ctx)
	default:
		fmt.Println("Kullanım: go run ./agent [bagla KOD | izle]")
	}
	if err != nil {
		log.Fatal("HATA: ", err)
	}
}

func printDevices(ctx context.Context) error {
	network, err := localNetwork(ctx)
	if err != nil {
		return err
	}
	path, err := configPath("aglar.json")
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