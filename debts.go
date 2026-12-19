package main

import "sort"

// Balance, bir kişinin evdeki durumudur.
// Artıysa alacaklı, eksiyse borçludur.
type Balance struct {
	UserID string `json:"user_id"`
	Name   string `json:"name"`
	Kurus  int64  `json:"balance_kurus"`
}

// Transfer, "From, To'ya şu kadar versin" demektir.
type Transfer struct {
	From     string `json:"from"`
	FromName string `json:"from_name"`
	To       string `json:"to"`
	ToName   string `json:"to_name"`
	Kurus    int64  `json:"amount_kurus"`
}

// Tutarı eşit böler. Artan kuruşlar baştaki kişilere birer birer dağıtılır,
// böylece paylar toplamı her zaman tutara eşit olur.
func splitEqually(amount int64, people int) []int64 {
	shares := make([]int64, people)
	base, extra := amount/int64(people), amount%int64(people)
	for i := range shares {
		shares[i] = base
		if int64(i) < extra {
			shares[i]++
		}
	}
	return shares
}

// En çok borçlu olanı en çok alacaklıyla eşleştirerek az sayıda ödeme çıkarır.
func settleUp(balances []Balance) []Transfer {
	var debtors, creditors []Balance
	for _, b := range balances {
		if b.Kurus < 0 {
			b.Kurus = -b.Kurus
			debtors = append(debtors, b)
		} else if b.Kurus > 0 {
			creditors = append(creditors, b)
		}
	}
	byAmount := func(list []Balance) {
		sort.SliceStable(list, func(i, j int) bool { return list[i].Kurus > list[j].Kurus })
	}
	byAmount(debtors)
	byAmount(creditors)

	transfers := []Transfer{}
	for d, c := 0, 0; d < len(debtors) && c < len(creditors); {
		debtor, creditor := &debtors[d], &creditors[c]
		amount := min(debtor.Kurus, creditor.Kurus)
		transfers = append(transfers, Transfer{
			From: debtor.UserID, FromName: debtor.Name,
			To: creditor.UserID, ToName: creditor.Name,
			Kurus: amount,
		})
		debtor.Kurus -= amount
		creditor.Kurus -= amount
		if debtor.Kurus == 0 {
			d++
		}
		if creditor.Kurus == 0 {
			c++
		}
	}
	return transfers
}