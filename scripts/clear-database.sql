-- Скрипт очистки базы данных
-- Удаляет все загруженные транзакции (tx_*) и состояние загрузки файлов
-- (etl_file_load_state, etl_file_parse_failures), чтобы следующий запуск ETL
-- загрузил файлы заново. История запусков (etl_operation_runs) сохраняется.
-- Использование: psql -h $DB_HOST -U $DB_USER -d $DB_NAME -f scripts/clear-database.sql
--
-- Список таблиц должен совпадать с models.ClearableTables() — это проверяет
-- тест cmd/clear-db.

TRUNCATE TABLE
    etl_file_load_state,
    etl_file_parse_failures,
    tx_bill_registration_21_23,
    tx_bill_storno_22_24,
    tx_bonus_accrual_9,
    tx_bonus_payment_32,
    tx_bonus_payment_33,
    tx_bonus_payment_82,
    tx_bonus_payment_83,
    tx_bonus_refund_10,
    tx_card_status_change_27,
    tx_cash_in_50,
    tx_cash_out_51,
    tx_counter_change_57,
    tx_document_cancel_56,
    tx_document_clients_65,
    tx_document_close_55,
    tx_document_close_gp_49,
    tx_document_close_kkt_45,
    tx_document_discount_35,
    tx_document_discount_37,
    tx_document_discount_85,
    tx_document_discount_87,
    tx_document_egais_120,
    tx_document_non_fin_close_58,
    tx_document_open_42,
    tx_document_rounding_38,
    tx_employee_accounting_doc_26,
    tx_employee_accounting_pos_29,
    tx_employee_registration_25,
    tx_fiscal_payment_40,
    tx_fiscal_payment_43,
    tx_item_kkt_6_16,
    tx_item_registration_1_11,
    tx_item_storno_2_12,
    tx_item_tax_4_14,
    tx_mark_unit_121,
    tx_modifier_registration_30,
    tx_modifier_storno_31,
    tx_non_fiscal_payment_36,
    tx_non_fiscal_payment_86,
    tx_position_discount_15,
    tx_position_discount_17,
    tx_prepayment_34,
    tx_prepayment_84,
    tx_report_z_63,
    tx_report_zless_60,
    tx_shift_close_61,
    tx_shift_open_62,
    tx_shift_open_doc_64,
    tx_special_price_3,
    tx_vat_kkt_88
CASCADE;

SELECT 'tx_item_registration_1_11' AS table_name, COUNT(*) AS remaining_rows FROM tx_item_registration_1_11
UNION ALL
SELECT 'tx_fiscal_payment_40', COUNT(*) FROM tx_fiscal_payment_40
UNION ALL
SELECT 'etl_file_load_state', COUNT(*) FROM etl_file_load_state;
