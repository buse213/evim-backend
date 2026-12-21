package main

import (
	"context"
	"log"
	"net/http"
	"time"
)

func main() {
	db, err := connectDB(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	log.Println("Veritabanına bağlandı")

	s := &Server{db: db}
	go s.cleanupLoop(context.Background())

	server := &http.Server{
		Addr:              "127.0.0.1:8080",
		Handler:           s.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	log.Println("Sunucu: http://localhost:8080")
	if err := server.ListenAndServe(); err != nil {
		log.Println(err)
	}
}