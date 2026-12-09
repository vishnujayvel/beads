-- Ignored migration 0032: ensure bd_events_journal carries the write_context
-- column on every clone. The twin of synced migration 0075, required by check
-- D of scripts/check-migration-hygiene.sh: a fresh clone builds the journal
-- from the ignored series with the main cursor already at-latest, so 0075
-- never runs there. Same guard as 0075.
SET @needs_write_context = IF(
    (SELECT COUNT(*) FROM INFORMATION_SCHEMA.TABLES
        WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'bd_events_journal') > 0
    AND
    (SELECT COUNT(*) FROM INFORMATION_SCHEMA.COLUMNS
        WHERE TABLE_SCHEMA = DATABASE()
          AND TABLE_NAME = 'bd_events_journal'
          AND COLUMN_NAME = 'write_context') = 0,
    1, 0
);
SET @sql = IF(@needs_write_context = 1,
    'ALTER TABLE bd_events_journal ADD COLUMN write_context LONGTEXT NULL',
    'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
