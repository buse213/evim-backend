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

// Ayarlar kullanıcının kendi klasöründe durur, projeye ve GitHub'a girmez.
func configPath(name string) (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "evim", name), nil
}

// Onaylanan ağların listesini okur.
func loadApproved(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var known []string
	if err := json.Unmarshal(data, &known); err != nil {
		return nil, fmt.Errorf("%s bozuk: %w", path, err)
	}
	return known, nil
}

// Bu ağ daha önce onaylandı mı? Onaylanmadıysa sorar ve cevabı hatırlar.
// Ağı modemin MAC adresinden tanır: IP aralığı başka ağlarla aynı olabilir.
func approved(network Network, path string, input io.Reader) (bool, error) {
	known, err := loadApproved(path)
	if err != nil {
		return false, err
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

	data, err := json.MarshalIndent(append(known, network.GatewayMAC), "", "  ")
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	return true, os.WriteFile(path, data, 0o600)
}