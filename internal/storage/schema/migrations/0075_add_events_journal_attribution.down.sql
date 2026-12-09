-- Reverse of 0075: drop the attribution column. The table is clone-local, so
-- this only forgets how this clone's rows were made. Pair it with a binary
-- rollback, as 0066's down notes.
SET @has_attribution = (
    SELECT COUNT(*) FROM INFORMATION_SCHEMA.COLUMNS
    WHERE TABLE_SCHEMA = DATABASE()
      AND TABLE_NAME = 'bd_events_journal'
      AND COLUMN_NAME = 'attribution'
);
SET @sql = IF(@has_attribution = 1,
    'ALTER TABLE bd_events_journal DROP COLUMN attribution',
    'SELECT 1');
PREPARE stmt FROM @sql; EXECUTE stmt; DEALLOCATE PREPARE stmt;
