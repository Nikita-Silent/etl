package parser

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/user/go-frontol-loader/pkg/models"
)

const maxScannerTokenSize = 4 * 1024 * 1024

// ParseFile parses a Frontol file and returns all transaction data grouped by type
func ParseFile(filePath string, sourceFolder string) (models.ParsedTransactions, *models.FileHeader, error) {
	// #nosec G304 -- filePath comes from configured input directories.
	file, err := os.Open(filePath)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to open file: %w", err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			return
		}
	}()

	// Parse file header (first 3 lines)
	header, err := parseFileHeader(file)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse file header: %w", err)
	}

	// Reset file position to beginning and skip header
	_, _ = file.Seek(0, 0)
	scanner := newScanner(file)

	// Skip first 3 lines (header)
	for range 3 {
		if !scanner.Scan() {
			return nil, nil, fmt.Errorf("file has insufficient lines")
		}
	}

	// Parse transactions
	transactions, err := parseTransactions(scanner, sourceFolder)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse transactions: %w", err)
	}

	return transactions, header, nil
}

// parseFileHeader parses the first 3 lines of the file
func parseFileHeader(file *os.File) (*models.FileHeader, error) {
	scanner := newScanner(file)

	// Read first line (processed flag)
	if !scanner.Scan() {
		return nil, fmt.Errorf("file is empty")
	}
	processedLine := strings.TrimSpace(scanner.Text())
	processed := processedLine == "1" || processedLine == "@"

	// Read second line (DB ID)
	if !scanner.Scan() {
		return nil, fmt.Errorf("file has only one line")
	}
	dbID := strings.TrimSpace(scanner.Text())

	// Read third line (report number)
	if !scanner.Scan() {
		return nil, fmt.Errorf("file has only two lines")
	}
	reportNum := strings.TrimSpace(scanner.Text())

	return &models.FileHeader{
		Processed: processed,
		DBID:      dbID,
		ReportNum: reportNum,
	}, nil
}

// parseTransactions parses all transaction lines in the file
func parseTransactions(scanner *bufio.Scanner, sourceFolder string) (models.ParsedTransactions, error) {
	result := models.ParsedTransactions{}

	lineNumber := 0
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())

		// Skip empty lines
		if line == "" {
			continue
		}

		// Parse transaction line
		transaction, err := parseTransactionLine(line, sourceFolder)
		if err != nil {
			return nil, fmt.Errorf("error parsing line %d: %w", lineNumber, err)
		}

		parsed, ok := transaction.(ParsedTransaction)
		if !ok {
			return nil, fmt.Errorf("unknown transaction type: %T", transaction)
		}
		if _, known := models.TxSchemas[parsed.Table]; !known {
			return nil, fmt.Errorf("unknown transaction table: %s", parsed.Table)
		}
		result.Add(parsed.Table, parsed.Value)
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading file: %w", err)
	}

	return result, nil
}

func newScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	buffer := make([]byte, 0, 64*1024)
	scanner.Buffer(buffer, maxScannerTokenSize)
	return scanner
}

// parseTransactionLine parses a single transaction line
func parseTransactionLine(line string, sourceFolder string) (any, error) {
	fields := strings.Split(line, ";")
	if len(fields) < 4 {
		return nil, fmt.Errorf("insufficient fields in line")
	}

	// Parse transaction type
	transactionType, err := strconv.Atoi(fields[3])
	if err != nil {
		return nil, fmt.Errorf("invalid transaction type: %s", fields[3])
	}

	// Use dispatcher to route to appropriate parser
	transactionTypeInfo, err := GetTransactionType(transactionType)
	if err != nil {
		return nil, fmt.Errorf("unhandled transaction type: %d", transactionType)
	}

	return transactionTypeInfo.Parser(fields, sourceFolder)
}

// ForeignDates сверяет поле 2 (дата транзакции, 02.01.2006) каждой строки после шапки
// с date и возвращает первую чужую дату и число строк с чужой датой. Строка без
// корректной даты — ошибка формата, а не чужая дата.
func ForeignDates(filePath string, date string) (string, int, error) {
	// #nosec G304 -- filePath comes from configured input directories.
	file, err := os.Open(filePath)
	if err != nil {
		return "", 0, fmt.Errorf("failed to open file: %w", err)
	}
	defer func() { _ = file.Close() }()

	first, count := "", 0
	scanner := newScanner(file)
	for lineNumber := 1; scanner.Scan(); lineNumber++ {
		line := strings.TrimSpace(scanner.Text())
		if lineNumber <= 3 || line == "" {
			continue
		}
		fields := strings.SplitN(line, ";", 3)
		if len(fields) < 2 {
			return "", 0, fmt.Errorf("line %d has no date field", lineNumber)
		}
		got := strings.TrimSpace(fields[1])
		if _, err := time.Parse("02.01.2006", got); err != nil {
			return "", 0, fmt.Errorf("line %d has invalid date %q", lineNumber, got)
		}
		if got != date {
			if count == 0 {
				first = got
			}
			count++
		}
	}
	return first, count, scanner.Err()
}
