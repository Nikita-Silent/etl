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

// parseBaseTransactionData parses common fields for all transaction types
func parseBaseTransactionData(fields []string, sourceFolder string) (models.BaseTransactionData, error) {
	base := models.BaseTransactionData{
		SourceFolder: sourceFolder,
	}

	// Parse required fields - need at least 4 fields for basic transaction data
	if len(fields) < 4 {
		return base, fmt.Errorf("insufficient fields for base transaction data")
	}

	// ID (field 1)
	base.ID = fields[0]

	// Date (field 2) - format: DD.MM.YYYY
	dateStr := fields[1]
	if dateStr != "" {
		date, err := time.Parse("02.01.2006", dateStr)
		if err != nil {
			// Use current date if parsing fails
			base.Date = time.Now()
		} else {
			base.Date = date
		}
	} else {
		// Use current date if field is empty
		base.Date = time.Now()
	}

	// Time (field 3) - format: HH:MM:SS
	timeStr := fields[2]
	if timeStr != "" {
		parsedTime, err := time.Parse("15:04:05", timeStr)
		if err != nil {
			// Use current time if parsing fails
			base.Time = time.Now()
		} else {
			base.Time = parsedTime
		}
	} else {
		// Use current time if field is empty
		base.Time = time.Now()
	}

	// Transaction Type (field 4)
	transactionType, err := strconv.Atoi(fields[3])
	if err != nil {
		return base, fmt.Errorf("invalid transaction type: %s", fields[3])
	}
	base.TransactionType = transactionType

	// Cash Register Code (field 5)
	if len(fields) > 4 {
		cashRegisterCode, err := strconv.ParseInt(fields[4], 10, 64)
		if err != nil {
			base.CashRegisterCode = 0
		} else {
			base.CashRegisterCode = cashRegisterCode
		}
	}

	// Document Number (field 6)
	if len(fields) > 5 {
		base.DocumentNumber = fields[5]
	}

	// Cashier Code (field 7)
	if len(fields) > 6 {
		base.CashierCode = fields[6]
	}

	// Shift Number (field 8)
	if len(fields) > 7 {
		if fields[7] != "" {
			shiftNumber, err := strconv.ParseInt(fields[7], 10, 64)
			if err != nil {
				base.ShiftNumber = 0
			} else {
				base.ShiftNumber = shiftNumber
			}
		} else {
			base.ShiftNumber = 0
		}
	}

	// Operation Type (field 9)
	if len(fields) > 8 {
		if fields[8] != "" {
			operationType, err := strconv.ParseInt(fields[8], 10, 64)
			if err != nil {
				base.OperationType = 0
			} else {
				base.OperationType = operationType
			}
		} else {
			base.OperationType = 0
		}
	}

	// Document Type Code (field 10)
	if len(fields) > 9 {
		if fields[9] != "" {
			documentTypeCode, err := strconv.ParseInt(fields[9], 10, 64)
			if err != nil {
				base.DocumentTypeCode = 0
			} else {
				base.DocumentTypeCode = documentTypeCode
			}
		} else {
			base.DocumentTypeCode = 0
		}
	}

	// Document Info (field 11)
	if len(fields) > 10 {
		base.DocumentInfo = fields[10]
	}

	// Enterprise ID (field 12)
	if len(fields) > 11 {
		if fields[11] != "" {
			enterpriseID, err := strconv.ParseInt(fields[11], 10, 64)
			if err != nil {
				base.EnterpriseID = 0
			} else {
				base.EnterpriseID = enterpriseID
			}
		} else {
			base.EnterpriseID = 0
		}
	}

	// Employee Code (field 13)
	if len(fields) > 12 {
		base.EmployeeCode = fields[12]
	}

	// Raw Data
	base.RawData = strings.Join(fields, ";")

	return base, nil
}
