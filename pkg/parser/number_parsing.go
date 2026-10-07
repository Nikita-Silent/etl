package parser

import (
	"fmt"
	"strconv"
)

// parseFloatWithComma разбирает дробное число из выгрузки Frontol.
//
// Грамматика: [-]цифры[(,|.)цифры]. Frontol пишет дробную часть через запятую
// (например, "182963,3", "0,500") и не использует разделители тысяч, поэтому
// "1,000" — это 1.0, а не тысяча. Точка допускается как альтернативный
// десятичный разделитель.
//
// Всё остальное отклоняется, а не обрезается молча: смешанные или повторные
// разделители ("1,234.56", "1.234.567"), экспонента, NaN/Inf, пробелы, знак "+",
// пустая целая или дробная часть.
func parseFloatWithComma(s string) (float64, error) {
	if s == "" {
		return 0, fmt.Errorf("invalid float: empty")
	}

	digits := s
	if digits[0] == '-' {
		digits = digits[1:]
	}

	sepIndex := -1
	for i := 0; i < len(digits); i++ {
		c := digits[i]
		switch {
		case c >= '0' && c <= '9':
		case c == ',' || c == '.':
			if sepIndex != -1 {
				return 0, fmt.Errorf("invalid float %q: more than one decimal separator", s)
			}
			sepIndex = i
		default:
			return 0, fmt.Errorf("invalid float %q: unexpected character %q", s, c)
		}
	}
	if len(digits) == 0 || sepIndex == 0 || sepIndex == len(digits)-1 {
		return 0, fmt.Errorf("invalid float %q: missing digits", s)
	}

	normalized := []byte(s)
	if sepIndex != -1 {
		normalized[len(s)-len(digits)+sepIndex] = '.'
	}
	val, err := strconv.ParseFloat(string(normalized), 64)
	if err != nil {
		return 0, fmt.Errorf("invalid float %q: %w", s, err)
	}
	return val, nil
}
