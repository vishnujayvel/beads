-- Migration 0075: an optional write_context document on every events-journal row
-- (prototype for GH#6880 and GH#7371).
--
-- actor (0066) names WHO owns a mutation and stays the only identity claim,
-- assignee and close rights read. write_context records HOW the write was made
-- without changing ownership: the tool that made it on the actor's behalf
-- (`via`, e.g. an agent a person launched) and where the actor value came
-- from (`actor_source`: flag, env, config, git or user). It holds a JSON
-- object in LONGTEXT (as 0068's documents do) so later Provenance V2 roles (#7510) can be added without another column;
-- NULL when the writer supplied none, and on every row written before it.
--
-- Guarded like 0066 and shipped with the ignored twin ignored/0032, because
-- bd_events_journal is a clone-local dolt-ignored table.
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
