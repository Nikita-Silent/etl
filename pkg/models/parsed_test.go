package models

import (
	"reflect"
	"slices"
	"testing"
)

func TestParsedTransactionsCountTablesDetails(t *testing.T) {
	p := ParsedTransactions{}
	if p.Count() != 0 || len(p.Tables()) != 0 || len(p.Details()) != 0 {
		t.Fatalf("empty ParsedTransactions: count=%d tables=%v details=%v", p.Count(), p.Tables(), p.Details())
	}

	p.Add("tx_special_price_3", TxSpecialPrice3{TransactionIDUnique: 10})
	p.Add("tx_item_registration_1_11", TxItemRegistration1_11{TransactionIDUnique: 1})
	p.Add("tx_item_registration_1_11", TxItemRegistration1_11{TransactionIDUnique: 2})
	p.Add("tx_bonus_accrual_9", TxBonusAccrual9{TransactionIDUnique: 20})
	p["tx_document_open_42"] = nil // пустые таблицы игнорируются

	if got := p.Count(); got != 4 {
		t.Fatalf("Count() = %d, want 4", got)
	}
	wantTables := []string{"tx_bonus_accrual_9", "tx_item_registration_1_11", "tx_special_price_3"}
	if got := p.Tables(); !slices.Equal(got, wantTables) {
		t.Fatalf("Tables() = %v, want %v", got, wantTables)
	}
	wantDetails := []TableCount{
		{TableName: "tx_bonus_accrual_9", Count: 1},
		{TableName: "tx_item_registration_1_11", Count: 2},
		{TableName: "tx_special_price_3", Count: 1},
	}
	if got := p.Details(); !reflect.DeepEqual(got, wantDetails) {
		t.Fatalf("Details() = %+v, want %+v", got, wantDetails)
	}
}

func TestParsedTransactionsManifest(t *testing.T) {
	p := ParsedTransactions{}
	p.Add("tx_item_registration_1_11", TxItemRegistration1_11{TransactionIDUnique: 1})
	p.Add("tx_item_registration_1_11", TxItemRegistration1_11{TransactionIDUnique: 2})
	// Алиас TxItemStorno2_12 использует TxID базовой структуры.
	p.Add("tx_item_storno_2_12", TxItemStorno2_12{TransactionIDUnique: 7})
	p["tx_bonus_accrual_9"] = nil

	want := map[string][]int64{
		"tx_item_registration_1_11": {1, 2},
		"tx_item_storno_2_12":       {7},
	}
	if got := p.Manifest(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Manifest() = %v, want %v", got, want)
	}
}
