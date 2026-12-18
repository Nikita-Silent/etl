package models

import "sort"

// TxRow — строка любой tx_* таблицы.
type TxRow interface {
	// TxID возвращает transaction_id_unique.
	TxID() int64
}

// TableCount — число строк, загружаемых в одну таблицу.
type TableCount struct {
	TableName string `json:"table_name"`
	Count     int    `json:"count"`
}

// ParsedTransactions — результат разбора файла: строки, сгруппированные по tx_* таблицам.
type ParsedTransactions map[string][]TxRow

// Add добавляет строку в таблицу.
func (p ParsedTransactions) Add(table string, row TxRow) {
	p[table] = append(p[table], row)
}

// Count возвращает общее число строк.
func (p ParsedTransactions) Count() int {
	total := 0
	for _, rows := range p {
		total += len(rows)
	}
	return total
}

// Tables возвращает непустые таблицы в стабильном (алфавитном) порядке.
func (p ParsedTransactions) Tables() []string {
	tables := make([]string, 0, len(p))
	for table, rows := range p {
		if len(rows) > 0 {
			tables = append(tables, table)
		}
	}
	sort.Strings(tables)
	return tables
}

// Details возвращает число строк по каждой непустой таблице в порядке Tables().
func (p ParsedTransactions) Details() []TableCount {
	tables := p.Tables()
	details := make([]TableCount, 0, len(tables))
	for _, table := range tables {
		details = append(details, TableCount{TableName: table, Count: len(p[table])})
	}
	return details
}

// Manifest возвращает transaction_id_unique строк по таблицам: проверка совпадения id
// с другой датой и лог stale_rows_kept при повторной выгрузке.
func (p ParsedTransactions) Manifest() map[string][]int64 {
	manifest := make(map[string][]int64, len(p))
	for table, rows := range p {
		if len(rows) == 0 {
			continue
		}
		ids := make([]int64, len(rows))
		for i, row := range rows {
			ids[i] = row.TxID()
		}
		manifest[table] = ids
	}
	return manifest
}
