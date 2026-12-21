package main

import (
	"context"
	"fmt"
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

	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if err := db.Ping(r.Context()); err != nil {
			http.Error(w, "veritabanına ulaşılamıyor", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "evim API ve veritabanı çalışıyor")
	})
	mux.HandleFunc("POST /auth/register", limitIP("register", 10, time.Hour, s.register))
	mux.HandleFunc("POST /auth/login", limitIP("login", 50, 15*time.Minute, s.login))
	mux.HandleFunc("POST /auth/logout", s.requireAuth(s.logout))
	mux.HandleFunc("GET /me", s.requireAuth(s.me))
	mux.HandleFunc("PATCH /me", s.requireAuth(s.updateMe))
	mux.HandleFunc("POST /me/password", s.requireAuth(limitUser("password", 5, 15*time.Minute, s.changePassword)))
	mux.HandleFunc("POST /me/delete", s.requireAuth(limitUser("delete", 5, 15*time.Minute, s.deleteMe)))

	mux.HandleFunc("POST /homes", s.requireAuth(s.createHome))
	mux.HandleFunc("GET /homes", s.requireAuth(s.listHomes))
	mux.HandleFunc("POST /homes/join", s.requireAuth(limitUser("join", 10, 15*time.Minute, s.joinHome)))
	mux.HandleFunc("GET /homes/{id}/members", s.requireAuth(s.listMembers))
	mux.HandleFunc("POST /homes/{id}/leave", s.requireMember(s.leaveHome))
	mux.HandleFunc("DELETE /homes/{id}/members/{userID}", s.requireMember(s.kickMember))
	mux.HandleFunc("POST /homes/{id}/invite-code", s.requireMember(s.renewInviteCode))

	mux.HandleFunc("GET /homes/{id}/items", s.requireMember(s.listItems))
	mux.HandleFunc("POST /homes/{id}/items", s.requireMember(notifyAfter(s.addItem)))
	mux.HandleFunc("PATCH /homes/{id}/items/{itemID}", s.requireMember(notifyAfter(s.updateItem)))
	mux.HandleFunc("DELETE /homes/{id}/items/{itemID}", s.requireMember(notifyAfter(s.deleteItem)))

	mux.HandleFunc("GET /homes/{id}/receipts", s.requireMember(s.listReceipts))
	mux.HandleFunc("POST /homes/{id}/receipts", s.requireMember(notifyAfter(s.addReceipt)))
	mux.HandleFunc("PUT /homes/{id}/receipts/{receiptID}", s.requireMember(notifyAfter(s.updateReceipt)))
	mux.HandleFunc("DELETE /homes/{id}/receipts/{receiptID}", s.requireMember(notifyAfter(s.deleteReceipt)))
	mux.HandleFunc("PUT /homes/{id}/receipts/{receiptID}/photo", s.requireMember(notifyAfter(s.putPhoto)))
	mux.HandleFunc("GET /homes/{id}/receipts/{receiptID}/photo", s.requireMember(s.getPhoto))

	mux.HandleFunc("GET /homes/{id}/pantry", s.requireMember(s.listPantry))
	mux.HandleFunc("POST /homes/{id}/pantry", s.requireMember(notifyAfter(s.addPantryItem)))
	mux.HandleFunc("PUT /homes/{id}/pantry/{itemID}", s.requireMember(notifyAfter(s.updatePantryItem)))
	mux.HandleFunc("POST /homes/{id}/pantry/{itemID}/finish", s.requireMember(notifyAfter(s.finishPantryItem)))
	mux.HandleFunc("GET /homes/{id}/products/{barcode}", s.requireMember(s.getProduct))

	mux.HandleFunc("GET /homes/{id}/expenses", s.requireMember(s.listExpenses))
	mux.HandleFunc("POST /homes/{id}/expenses", s.requireMember(notifyAfter(s.addExpense)))
	mux.HandleFunc("PUT /homes/{id}/expenses/{expenseID}", s.requireMember(notifyAfter(s.updateExpense)))
	mux.HandleFunc("DELETE /homes/{id}/expenses/{expenseID}", s.requireMember(notifyAfter(s.deleteExpense)))
	mux.HandleFunc("GET /homes/{id}/balances", s.requireMember(s.getBalances))
	mux.HandleFunc("POST /homes/{id}/settlements", s.requireMember(notifyAfter(s.addSettlement)))

	mux.HandleFunc("GET /homes/{id}/bills", s.requireMember(s.listBills))
	mux.HandleFunc("POST /homes/{id}/bills", s.requireMember(notifyAfter(s.addBill)))
	mux.HandleFunc("PUT /homes/{id}/bills/{billID}", s.requireMember(notifyAfter(s.updateBill)))
	mux.HandleFunc("DELETE /homes/{id}/bills/{billID}", s.requireMember(notifyAfter(s.deleteBill)))
	mux.HandleFunc("POST /homes/{id}/bills/{billID}/pay", s.requireMember(notifyAfter(s.payBill)))

	mux.HandleFunc("GET /homes/{id}/chores", s.requireMember(s.listChores))
	mux.HandleFunc("POST /homes/{id}/chores", s.requireMember(notifyAfter(s.addChore)))
	mux.HandleFunc("PUT /homes/{id}/chores/{choreID}", s.requireMember(notifyAfter(s.updateChore)))
	mux.HandleFunc("DELETE /homes/{id}/chores/{choreID}", s.requireMember(notifyAfter(s.deleteChore)))
	mux.HandleFunc("POST /homes/{id}/chores/{choreID}/done", s.requireMember(notifyAfter(s.doneChore)))

	mux.HandleFunc("GET /homes/{id}/devices", s.requireMember(s.listDevices))
	mux.HandleFunc("PATCH /homes/{id}/devices/{mac}", s.requireMember(notifyAfter(s.nameDevice)))
	mux.HandleFunc("DELETE /homes/{id}/devices/{mac}", s.requireMember(notifyAfter(s.forgetDevice)))
	mux.HandleFunc("POST /homes/{id}/scanner/code", s.requireMember(s.createPairingCode))
	mux.HandleFunc("POST /scanner/pair", limitIP("pair", 10, 15*time.Minute, s.pairScanner))
	mux.HandleFunc("POST /scanner/report", s.reportDevices)

	mux.HandleFunc("GET /homes/{id}/live", s.requireMember(s.live))

	server := &http.Server{
		Addr:              "127.0.0.1:8080",
		Handler:           mux,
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