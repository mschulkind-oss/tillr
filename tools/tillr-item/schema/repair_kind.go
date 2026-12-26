package schema

// RepairKindBackfill gives items.repair_kind to unfinished repairs that the loop or sync
// recorded as filed. It runs once, when the column is first added to a store
// (store.RegisterColumnBackfill).
//
// An item qualifies only when its stored intake_source is generated, it is not finished,
// and its item.add event names the loop (filed_by 'drain') or sync (filed_by 'sync') as
// the filer. Its ID prefix then selects the kind, because the loop chose that prefix. The
// prefixes match cutoffadmission.RepairKindPrefixes; a test holds them equal. A name alone never
// grants a kind: an item without a recorded loop or sync filing keeps ”.
const RepairKindBackfill = `UPDATE items SET repair_kind = CASE
  WHEN substr(item_id, 1, 11) = 'fixer-main-' THEN 'trunk-fixer'
  WHEN substr(item_id, 1, 7) = 'defect-' THEN 'defect'
  WHEN substr(item_id, 1, 6) = 'flaky-' THEN 'flaky-check'
  WHEN substr(item_id, 1, 11) = 'slow-check-' THEN 'slow-check'
  WHEN substr(item_id, 1, 13) = 'heavy-repair-' THEN 'heavy-check'
  WHEN substr(item_id, 1, 12) = 'sync-remote-' THEN 'remote-sync'
  WHEN substr(item_id, 1, 16) = 'repair-disabled-' THEN 'disabled-test'
  ELSE '' END
WHERE repair_kind = ''
  AND intake_source = 'generated'
  AND state NOT IN ('landed', 'closed', 'resolved-elsewhere')
  AND item_id IN (
    SELECT object_id FROM events
    WHERE kind = 'item.add' AND object_id IS NOT NULL AND json_valid(payload)
      AND json_extract(payload, '$.filed_by') IN ('drain', 'sync'))`
