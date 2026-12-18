package parser

import (
	"fmt"
	"math"
	"testing"

	"github.com/user/go-frontol-loader/pkg/models"
)

func TestGetTransactionTypeUnsupported(t *testing.T) {
	invalidTypes := []int{-1, 0, 5, 7, 8, 9999, math.MaxInt}
	for _, typeCode := range invalidTypes {
		t.Run(fmt.Sprintf("type_%d", typeCode), func(t *testing.T) {
			if _, err := GetTransactionType(typeCode); err == nil {
				t.Fatalf("GetTransactionType(%d) expected error, got nil", typeCode)
			}
		})
	}
}

// Контракт диспетчера: код операции Frontol -> таблица. Каждая таблица из TxSchemas
// должна иметь код, и каждый код должен вести в известную таблицу.
func TestGetTransactionTypeSupported(t *testing.T) {
	want := map[int]string{
		1: "tx_item_registration_1_11", 11: "tx_item_registration_1_11",
		2: "tx_item_storno_2_12", 12: "tx_item_storno_2_12",
		3: "tx_special_price_3",
		4: "tx_item_tax_4_14", 14: "tx_item_tax_4_14",
		6: "tx_item_kkt_6_16", 16: "tx_item_kkt_6_16",
		9: "tx_bonus_accrual_9", 10: "tx_bonus_refund_10",
		15: "tx_position_discount_15", 17: "tx_position_discount_17",
		21: "tx_bill_registration_21_23", 23: "tx_bill_registration_21_23",
		22: "tx_bill_storno_22_24", 24: "tx_bill_storno_22_24",
		25: "tx_employee_registration_25", 26: "tx_employee_accounting_doc_26",
		27: "tx_card_status_change_27", 29: "tx_employee_accounting_pos_29",
		30: "tx_modifier_registration_30", 31: "tx_modifier_storno_31",
		32: "tx_bonus_payment_32", 33: "tx_bonus_payment_33", 82: "tx_bonus_payment_82", 83: "tx_bonus_payment_83",
		34: "tx_prepayment_34", 84: "tx_prepayment_84",
		35: "tx_document_discount_35", 37: "tx_document_discount_37", 85: "tx_document_discount_85", 87: "tx_document_discount_87",
		36: "tx_non_fiscal_payment_36", 86: "tx_non_fiscal_payment_86",
		38: "tx_document_rounding_38",
		40: "tx_fiscal_payment_40", 43: "tx_fiscal_payment_43",
		42: "tx_document_open_42", 45: "tx_document_close_kkt_45", 49: "tx_document_close_gp_49",
		55: "tx_document_close_55", 56: "tx_document_cancel_56", 58: "tx_document_non_fin_close_58",
		65: "tx_document_clients_65", 120: "tx_document_egais_120",
		50: "tx_cash_in_50", 51: "tx_cash_out_51",
		57: "tx_counter_change_57",
		60: "tx_report_zless_60", 61: "tx_shift_close_61", 62: "tx_shift_open_62", 63: "tx_report_z_63", 64: "tx_shift_open_doc_64",
		88: "tx_vat_kkt_88", 121: "tx_mark_unit_121",
	}
	covered := map[string]bool{}
	for code, table := range want {
		txType, err := GetTransactionType(code)
		if err != nil {
			t.Fatalf("GetTransactionType(%d) unexpected error: %v", code, err)
		}
		parsed, err := txType.Parser([]string{}, "source")
		if err != nil {
			t.Fatalf("Parser(%d) unexpected error: %v", code, err)
		}
		if got := parsed.(ParsedTransaction).Table; got != table {
			t.Fatalf("code %d -> table %s, want %s", code, got, table)
		}
		if _, ok := models.TxSchemas[table]; !ok {
			t.Fatalf("code %d -> table %s missing in TxSchemas", code, table)
		}
		covered[table] = true
	}
	for table := range models.TxSchemas {
		if !covered[table] {
			t.Errorf("table %s has no transaction code", table)
		}
	}
}
