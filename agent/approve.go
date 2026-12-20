package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Onaylanan ağların listesi: kullanıcının kendi ayar klasöründe durur,
// projeye ve GitHub'a girmez.
func approvalsPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "evim", "aglar.json"), nil
}

// Bu ağ daha önce onaylandı mı? Onaylanmadıysa sorar ve cevabı hatırlar.
// Ağı modemin MAC adresinden tanır: IP aralığı başka ağlarla aynı olabilir.
func approved(network Network, path string, input io.Reader) (bool, error) {
	var known []string
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err == nil {
		if err := json.Unmarshal(data, &known); err != nil {
			return false, fmt.Errorf("%s bozuk: %w", path, err)
		}
	}
	if slices.Contains(known, network.GatewayMAC) {
		return true, nil
	}

	fmt.Printf("Bu ağı ilk kez görüyorum: %s (modem %s, %s)\n", network.Prefix, network.Gateway, network.GatewayMAC)
	fmt.Println("Yurt, okul, iş yeri ya da kafe ağını tarama.")
	fmt.Print("Bu ağ senin mi? Taramak için evet yaz: ")
	answer, _ := bufio.NewReader(input).ReadString('\n')
	if strings.TrimSpace(strings.ToLower(answer)) != "evet" {
		return false, nil
	}

	data, err = json.MarshalIndent(append(known, network.GatewayMAC), "", "  ")
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	return true, os.WriteFile(path, data, 0o600)
}