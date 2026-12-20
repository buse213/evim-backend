package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const scanEvery = 5 * time.Minute

func serverURL() string {
	if url := os.Getenv("EVIM_API"); url != "" {
		return url
	}
	return "http://127.0.0.1:8080"
}

// Sunucuya JSON gönderir, cevabı out içine yazar.
func post(ctx context.Context, path, token string, body, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL()+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return errors.New("sunucuya ulaşılamadı, çalışıyor mu? (go run .)")
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		var problem struct {
			Error string `json:"error"`
		}
		json.NewDecoder(response.Body).Decode(&problem)
		return fmt.Errorf("sunucu: %s (%d)", problem.Error, response.StatusCode)
	}
	return json.NewDecoder(response.Body).Decode(out)
}

// Telefondaki kodu verip bu bilgisayar için kalıcı bir anahtar alır.
func pair(ctx context.Context, code string) error {
	var answer struct {
		Token string `json:"token"`
	}
	if err := post(ctx, "/scanner/pair", "", map[string]string{"code": code}, &answer); err != nil {
		return err
	}
	path, err := configPath("anahtar")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(answer.Token), 0o600)
}

// Ctrl+C ile durdurulana kadar 5 dakikada bir tarar ve sunucuya gönderir.
func watch(ctx context.Context) error {
	path, err := configPath("anahtar")
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return errors.New("önce eşleştir: go run ./agent bagla KOD")
	}
	token := strings.TrimSpace(string(data))

	fmt.Println("Ağ 5 dakikada bir taranacak. Durdurmak için Ctrl+C.")
	for {
		count, err := scanAndSend(ctx, token)
		now := time.Now().Format("15:04")
		if err != nil {
			fmt.Println(now, "atlandı:", err)
		} else {
			fmt.Println(now, count, "cihaz gönderildi")
		}
		if !sleep(ctx, scanEvery) {
			return nil
		}
	}
}

// Bilgisayar başka bir ağa geçmiş olabilir. Bu yüzden onay her taramada
// yeniden kontrol edilir: onaylanmamış ağ asla taranmaz.
func scanAndSend(ctx context.Context, token string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	network, err := localNetwork(ctx)
	if err != nil {
		return 0, err
	}
	path, err := configPath("aglar.json")
	if err != nil {
		return 0, err
	}
	known, err := loadApproved(path)
	if err != nil {
		return 0, err
	}
	if !slices.Contains(known, network.GatewayMAC) {
		return 0, errors.New("bu ağ onaylı değil. Senin ağınsa önce: go run ./agent")
	}
	devices, err := scan(ctx, network)
	if err != nil {
		return 0, err
	}

	list := make([]map[string]any, len(devices))
	for i, d := range devices {
		list[i] = map[string]any{
			"mac": d.MAC, "ip": d.IP.String(), "hostname": d.Name,
			"vendor": d.Vendor, "kind": d.Kind, "random_mac": isRandomMAC(d.MAC),
		}
	}
	var answer struct {
		Saved int `json:"saved"`
	}
	err = post(ctx, "/scanner/report", token, map[string]any{"devices": list}, &answer)
	return answer.Saved, err
}