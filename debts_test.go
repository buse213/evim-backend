package main

import (
	"math/rand"
	"strconv"
	"testing"
)

func TestSplitEqually(t *testing.T) {
	// 100,00 TL üç kişiye tam bölünmez: 33,34 + 33,33 + 33,33
	got := splitEqually(10000, 3)
	if got[0] != 3334 || got[1] != 3333 || got[2] != 3333 {
		t.Fatalf("beklenmeyen paylar: %v", got)
	}
}

func TestSettleUp(t *testing.T) {
	// Buse 600 ödedi, üç kişi bölüştü.
	got := settleUp([]Balance{
		{UserID: "buse", Kurus: 40000},
		{UserID: "ayse", Kurus: -20000},
		{UserID: "can", Kurus: -20000},
	})
	if len(got) != 2 {
		t.Fatalf("2 ödeme bekleniyordu: %v", got)
	}
	for _, transfer := range got {
		if transfer.To != "buse" || transfer.Kurus != 20000 {
			t.Fatalf("yanlış ödeme: %+v", transfer)
		}
	}
}

// Rastgele masraflarda bile kuruş kaybolmamalı ve sonunda herkes sıfırlanmalı.
func TestNoMoneyLost(t *testing.T) {
	for range 1000 {
		people := rand.Intn(8) + 1
		balances := make([]Balance, people)
		for i := range balances {
			balances[i].UserID = strconv.Itoa(i)
		}
		for range 20 {
			amount := rand.Int63n(1_000_000) + 1
			balances[rand.Intn(people)].Kurus += amount
			for i, share := range splitEqually(amount, people) {
				balances[i].Kurus -= share
			}
		}

		transfers := settleUp(balances)
		if len(transfers) > people-1 {
			t.Fatalf("%d kişi için %d ödeme fazla", people, len(transfers))
		}
		for _, transfer := range transfers {
			from, _ := strconv.Atoi(transfer.From)
			to, _ := strconv.Atoi(transfer.To)
			balances[from].Kurus += transfer.Kurus
			balances[to].Kurus -= transfer.Kurus
		}
		for _, b := range balances {
			if b.Kurus != 0 {
				t.Fatalf("ödemelerden sonra borç kaldı: %+v", b)
			}
		}
	}
}