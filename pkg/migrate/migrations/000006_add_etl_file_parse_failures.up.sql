-- Migration: 000006_add_etl_file_parse_failures
-- Description: Durable quarantine for response files that failed to parse.
-- Replaces the local LOCAL_DIR/.etl-state JSON files, which were lost on
-- container restart and grew without bound.
--
-- A file is quarantined per (logical_key, content_hash): a corrected re-export
-- with different content is processed normally. To retry the same content
-- (e.g. after a parser fix), delete its row.

CREATE TABLE etl_file_parse_failures (
  logical_key TEXT NOT NULL,
  content_hash TEXT NOT NULL,
  remote_path TEXT NOT NULL,
  requested_date DATE,
  source_folder TEXT NOT NULL,
  last_error TEXT NOT NULL,
  attempts INTEGER NOT NULL DEFAULT 1,
  first_failed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  last_failed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  PRIMARY KEY (logical_key, content_hash)
);

CREATE INDEX etl_file_parse_failures_source_folder_idx
  ON etl_file_parse_failures (source_folder);
