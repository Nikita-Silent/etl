// TxID methods for the tx_* models (aliases in tx_models.go reuse these).
// Every parsed table type must implement TxRow: parser.wrapParsed[T models.TxRow]
// enforces it at compile time.

package models

func (t TxItemRegistration1_11) TxID() int64 { return t.TransactionIDUnique }

func (t TxItemTax4_14) TxID() int64 { return t.TransactionIDUnique }

func (t TxItemKKT6_16) TxID() int64 { return t.TransactionIDUnique }

func (t TxDocumentDiscount35) TxID() int64 { return t.TransactionIDUnique }

func (t TxNonFiscalPayment36) TxID() int64 { return t.TransactionIDUnique }

func (t TxFiscalPayment40) TxID() int64 { return t.TransactionIDUnique }

func (t TxDocumentOpen42) TxID() int64 { return t.TransactionIDUnique }

func (t TxVATKKT88) TxID() int64 { return t.TransactionIDUnique }

func (t TxCashIn50) TxID() int64 { return t.TransactionIDUnique }

func (t TxCounterChange57) TxID() int64 { return t.TransactionIDUnique }

func (t TxReportZless60) TxID() int64 { return t.TransactionIDUnique }

func (t TxMarkUnit121) TxID() int64 { return t.TransactionIDUnique }

func (t TxSpecialPrice3) TxID() int64 { return t.TransactionIDUnique }

func (t TxBonusAccrual9) TxID() int64 { return t.TransactionIDUnique }

func (t TxPositionDiscount15) TxID() int64 { return t.TransactionIDUnique }

func (t TxBillRegistration21_23) TxID() int64 { return t.TransactionIDUnique }

func (t TxEmployeeRegistration25) TxID() int64 { return t.TransactionIDUnique }

func (t TxEmployeeAccountingDoc26) TxID() int64 { return t.TransactionIDUnique }

func (t TxCardStatusChange27) TxID() int64 { return t.TransactionIDUnique }

func (t TxModifierRegistration30) TxID() int64 { return t.TransactionIDUnique }

func (t TxBonusPayment32) TxID() int64 { return t.TransactionIDUnique }

func (t TxPrepayment34) TxID() int64 { return t.TransactionIDUnique }
