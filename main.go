package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
)

func main() {
	db, err := connectDB(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	log.Println("Veritabanına bağlandı")

	s := &Server{db: db}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if err := db.Ping(r.Context()); err != nil {
			http.Error(w, "veritabanına ulaşılamıyor", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "evim API ve veritabanı çalışıyor")
	})
	mux.HandleFunc("POST /auth/register", s.register)
	mux.HandleFunc("POST /auth/login", s.login)
	mux.HandleFunc("GET /me", s.requireAuth(s.me))

	mux.HandleFunc("POST /homes", s.requireAuth(s.createHome))
	mux.HandleFunc("GET /homes", s.requireAuth(s.listHomes))
	mux.HandleFunc("POST /homes/join", s.requireAuth(s.joinHome))
	mux.HandleFunc("GET /homes/{id}/members", s.requireAuth(s.listMembers))

	mux.HandleFunc("GET /homes/{id}/items", s.requireMember(s.listItems))
	mux.HandleFunc("POST /homes/{id}/items", s.requireMember(notifyAfter(s.addItem)))
	mux.HandleFunc("PATCH /homes/{id}/items/{itemID}", s.requireMember(notifyAfter(s.updateItem)))
	mux.HandleFunc("DELETE /homes/{id}/items/{itemID}", s.requireMember(notifyAfter(s.deleteItem)))

	mux.HandleFunc("GET /homes/{id}/receipts", s.requireMember(s.listReceipts))
	mux.HandleFunc("POST /homes/{id}/receipts", s.requireMember(notifyAfter(s.addReceipt)))
	mux.HandleFunc("DELETE /homes/{id}/receipts/{receiptID}", s.requireMember(notifyAfter(s.deleteReceipt)))
	mux.HandleFunc("PUT /homes/{id}/receipts/{receiptID}/photo", s.requireMember(notifyAfter(s.putPhoto)))
	mux.HandleFunc("GET /homes/{id}/receipts/{receiptID}/photo", s.requireMember(s.getPhoto))

	mux.HandleFunc("GET /homes/{id}/pantry", s.requireMember(s.listPantry))
	mux.HandleFunc("POST /homes/{id}/pantry", s.requireMember(notifyAfter(s.addPantryItem)))
	mux.HandleFunc("POST /homes/{id}/pantry/{itemID}/finish", s.requireMember(notifyAfter(s.finishPantryItem)))
	mux.HandleFunc("GET /homes/{id}/products/{barcode}", s.requireMember(s.getProduct))

	mux.HandleFunc("GET /homes/{id}/live", s.requireMember(s.live))

	log.Println("Sunucu: http://localhost:8080")
	if err := http.ListenAndServe("127.0.0.1:8080", mux); err != nil {
		log.Println(err)
	}
}
