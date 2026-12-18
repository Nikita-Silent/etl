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

func TestGetTransactionTypeSupported(t *testing.T) {
	supported := 0
	for code := range 1000 {
		txType, err := GetTransactionType(code)
		if err != nil {
			continue
		}
		supported++
		if txType.Type != code || txType.Parser == nil {
			t.Fatalf("GetTransactionType(%d) = %+v", code, txType)
		}
		if _, err := txType.Parser([]string{}, "source"); err != nil {
			t.Fatalf("Parser(%d) unexpected error: %v", code, err)
		}
	}
	if supported < len(models.TxSchemas) {
		t.Fatalf("supported types = %d, want >= %d (TxSchemas)", supported, len(models.TxSchemas))
	}
}
