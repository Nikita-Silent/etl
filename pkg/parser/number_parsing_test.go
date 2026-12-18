package parser

import (
	"strings"
	"testing"
)

func TestParseFloatWithComma(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    float64
		wantErr bool
	}{
		{name: "dot_decimal", input: "1.25", want: 1.25},
		{name: "comma_decimal", input: "1,25", want: 1.25},
		{name: "integer", input: "42", want: 42},
		{name: "zero", input: "0", want: 0},
		{name: "negative", input: "-2,5", want: -2.5},
		{name: "negative_integer", input: "-7", want: -7},
		// Frontol не использует разделители тысяч: три знака после запятой — это дробная часть.
		{name: "three_decimals_weight", input: "0,500", want: 0.5},
		{name: "three_decimals", input: "1,000", want: 1},
		{name: "six_decimals", input: "12,345678", want: 12.345678},
		{name: "large_amount", input: "99999999,99", want: 99999999.99},
		{name: "export_style_amount", input: "123456,7", want: 123456.7},

		{name: "mixed_separators", input: "1,234.56", wantErr: true},
		{name: "mixed_separators_reversed", input: "1.234,56", wantErr: true},
		{name: "multiple_commas", input: "1,234,567", wantErr: true},
		{name: "multiple_dots", input: "1.234.567", wantErr: true},
		{name: "leading_separator", input: ",5", wantErr: true},
		{name: "trailing_separator", input: "5,", wantErr: true},
		{name: "only_minus", input: "-", wantErr: true},
		{name: "plus_sign", input: "+5", wantErr: true},
		{name: "exponent", input: "1e5", wantErr: true},
		{name: "nan", input: "NaN", wantErr: true},
		{name: "inf", input: "Inf", wantErr: true},
		{name: "negative_inf", input: "-Inf", wantErr: true},
		{name: "hex", input: "0x1p3", wantErr: true},
		{name: "spaces", input: " 1,5", wantErr: true},
		{name: "inner_space", input: "1 000", wantErr: true},
		{name: "invalid_chars", input: "abc", wantErr: true},
		{name: "empty", input: "", wantErr: true},
		{name: "overflow", input: "1" + strings.Repeat("0", 400), wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseFloatWithComma(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseFloatWithComma(%q) = %v, expected error", tt.input, got)
				}
				if got != 0 {
					t.Fatalf("parseFloatWithComma() = %v, want 0 on error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseFloatWithComma(%q) unexpected error: %v", tt.input, err)
			}
			if got != tt.want {
				t.Fatalf("parseFloatWithComma(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}
