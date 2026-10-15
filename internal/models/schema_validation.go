package models

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// DatabaseKind identifies only schema layouts that this release can adopt
// without guessing. Any other layout is rejected before migration.
type DatabaseKind string

const (
	DatabaseEmpty                DatabaseKind = "empty"
	DatabaseLegacyUnversioned    DatabaseKind = "legacy-unversioned"
	DatabasePhaseOneUnidentified DatabaseKind = "phase-one-unidentified"
	DatabaseVersionTwo           DatabaseKind = "version-two"
	DatabaseVersionThree         DatabaseKind = "version-three"
	DatabaseCurrent              DatabaseKind = "current"
)

// DatabaseInspection is the immutable result of fail-closed database
// recognition.
type DatabaseInspection struct {
	ApplicationID int
	SchemaVersion int
	Kind          DatabaseKind
}

// NeedsMigration reports whether startup must create a backup before applying
// the ordered migration.
func (inspection DatabaseInspection) NeedsMigration() bool {
	return inspection.Kind == DatabaseLegacyUnversioned || inspection.Kind == DatabasePhaseOneUnidentified || inspection.Kind == DatabaseVersionTwo || inspection.Kind == DatabaseVersionThree
}

type schemaQuerier interface {
	QueryContext(context.Context, string, ...interface{}) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...interface{}) *sql.Row
}

type schemaObject struct {
	ObjectType string
	Name       string
	TableName  string
	SQL        string
}

type columnSchema struct {
	Name       string
	TypeName   string
	NotNull    int
	Default    sql.NullString
	PrimaryKey int
	Hidden     int
}

type foreignKeySchema struct {
	Sequence     int
	ParentTable  string
	FromColumn   string
	ParentColumn string
	OnUpdate     string
	OnDelete     string
	Match        string
}

type indexColumnSchema struct {
	Name       sql.NullString
	Descending int
	Collation  sql.NullString
}

type indexSchema struct {
	Name      string
	Unique    int
	Origin    string
	Partial   int
	Predicate string
	Columns   []indexColumnSchema
}

type tableSchema struct {
	Columns     []columnSchema
	ForeignKeys []foreignKeySchema
	Indexes     []indexSchema
}

type schemaSnapshot struct {
	Objects map[string]schemaObject
	Tables  map[string]tableSchema
}

var canonicalSchema = struct {
	sync.Once
	snapshot schemaSnapshot
	err      error
}{}

var legacyExcludedTables = map[string]struct{}{
	"queues":               {},
	"queue_entries":        {},
	"queue_playback_state": {},
	"queue_app_state":      {},
	"scrobble_queue":       {},
}

// These tables did not exist in any recognized pre-auth layout. Keep their
// complete definitions strict, including every CHECK and composite constraint.
var authSchemaTables = map[string]struct{}{
	"auth_pairing_codes":       {},
	"auth_clients":             {},
	"auth_sessions":            {},
	"auth_access_tokens":       {},
	"auth_refresh_credentials": {},
}

var checkConstrainedTables = map[string]struct{}{
	"backend_instance":     {},
	"queues":               {},
	"queue_entries":        {},
	"queue_playback_state": {},
	"queue_app_state":      {},
}

// InspectDatabase identifies and completely validates a database without
// mutating schema metadata, journal mode, or application objects.
func InspectDatabase(ctx context.Context, db *sql.DB) (inspection DatabaseInspection, returnErr error) {
	if ctx == nil {
		return DatabaseInspection{}, errors.New("database inspection context is required")
	}
	if db == nil {
		return DatabaseInspection{}, errors.New("database inspection handle is required")
	}
	// Keep metadata and nested schema queries on one connection and snapshot.
	// Querying through the pool while index rows are open otherwise requires
	// another connection and can deadlock a single-connection database.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return DatabaseInspection{}, fmt.Errorf("begin database inspection: %w", err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			returnErr = errors.Join(returnErr, fmt.Errorf("roll back database inspection: %w", rollbackErr))
		}
	}()
	inspection, err = inspectDatabase(ctx, tx)
	if err != nil {
		return DatabaseInspection{}, err
	}
	if err := tx.Commit(); err != nil {
		return DatabaseInspection{}, fmt.Errorf("finish database inspection: %w", err)
	}
	return inspection, nil
}

func inspectDatabase(ctx context.Context, queryer schemaQuerier) (DatabaseInspection, error) {
	var applicationID int
	if err := queryer.QueryRowContext(ctx, "PRAGMA application_id").Scan(&applicationID); err != nil {
		return DatabaseInspection{}, fmt.Errorf("read database application id: %w", err)
	}
	var version int
	if err := queryer.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return DatabaseInspection{}, fmt.Errorf("read database schema version: %w", err)
	}

	objects, err := loadSchemaObjects(ctx, queryer)
	if err != nil {
		return DatabaseInspection{}, err
	}
	if len(objects) == 0 {
		if applicationID != 0 || version != 0 {
			return DatabaseInspection{}, fmt.Errorf(
				"database has no application schema but application_id=%d and user_version=%d",
				applicationID,
				version,
			)
		}
		return DatabaseInspection{Kind: DatabaseEmpty}, nil
	}

	inspection := DatabaseInspection{ApplicationID: applicationID, SchemaVersion: version}
	switch applicationID {
	case 0:
		switch version {
		case 0:
			if err := validateKnownSchema(ctx, queryer, DatabaseLegacyUnversioned); err != nil {
				return DatabaseInspection{}, fmt.Errorf("unrecognized unstamped database: %w", err)
			}
			inspection.Kind = DatabaseLegacyUnversioned
		case 1:
			if err := validateKnownSchema(ctx, queryer, DatabasePhaseOneUnidentified); err != nil {
				return DatabaseInspection{}, fmt.Errorf("invalid Phase 1 version-1 database: %w", err)
			}
			inspection.Kind = DatabasePhaseOneUnidentified
		default:
			return DatabaseInspection{}, fmt.Errorf(
				"unstamped database has unsupported user_version %d",
				version,
			)
		}
	case ApplicationID:
		if version > CurrentSchemaVersion {
			return DatabaseInspection{}, fmt.Errorf(
				"database schema version %d is newer than supported version %d",
				version,
				CurrentSchemaVersion,
			)
		}
		if version == 2 {
			if err := validateKnownSchema(ctx, queryer, DatabaseVersionTwo); err != nil {
				return DatabaseInspection{}, fmt.Errorf("invalid version-2 application database: %w", err)
			}
			inspection.Kind = DatabaseVersionTwo
			return inspection, nil
		}
		if version == 3 {
			if err := validateKnownSchema(ctx, queryer, DatabaseVersionThree); err != nil {
				return DatabaseInspection{}, fmt.Errorf("invalid version-3 application database: %w", err)
			}
			inspection.Kind = DatabaseVersionThree
			return inspection, nil
		}
		if version != CurrentSchemaVersion {
			return DatabaseInspection{}, fmt.Errorf(
				"database application_id is WMP1 but user_version=%d; expected %d",
				version,
				CurrentSchemaVersion,
			)
		}
		if err := validateKnownSchema(ctx, queryer, DatabaseCurrent); err != nil {
			return DatabaseInspection{}, fmt.Errorf("invalid current application database: %w", err)
		}
		inspection.Kind = DatabaseCurrent
	default:
		return DatabaseInspection{}, fmt.Errorf(
			"database application_id 0x%08X does not match WMP1 (0x%08X)",
			uint32(applicationID),
			uint32(ApplicationID),
		)
	}
	return inspection, nil
}

// InitializeSchema creates or migrates a recognized schema. Recognition is
// repeated inside the transaction so DDL and both SQLite identity fields are
// committed atomically with final schema and foreign-key validation.
func InitializeSchema(ctx context.Context, db *sql.DB) (returnErr error) {
	return initializeSchema(ctx, db, rand.Reader)
}

func initializeSchema(ctx context.Context, db *sql.DB, entropy io.Reader) (returnErr error) {
	if ctx == nil {
		return errors.New("schema migration context is required")
	}
	if db == nil {
		return errors.New("schema migration handle is required")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin schema migration: %w", err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			returnErr = errors.Join(returnErr, fmt.Errorf("roll back schema migration: %w", rollbackErr))
		}
	}()

	inspection, err := inspectDatabase(ctx, tx)
	if err != nil {
		return err
	}
	version := inspection.SchemaVersion
	switch inspection.Kind {
	case DatabaseEmpty, DatabaseLegacyUnversioned:
		if err := createJunctionTableSchema(ctx, tx); err != nil {
			return fmt.Errorf("create database schema: %w", err)
		}
		if err := migrateColumns(ctx, tx); err != nil {
			return err
		}
		version = 2
	case DatabasePhaseOneUnidentified:
		// The recognized unstamped version-1 layout is identical to version 2.
		version = 2
	case DatabaseVersionTwo, DatabaseVersionThree, DatabaseCurrent:
		// All stamped layouts were completely validated above.
	default:
		return fmt.Errorf("unsupported recognized database kind %q", inspection.Kind)
	}

	for version < CurrentSchemaVersion {
		switch version {
		case 2:
			if err := migrateVersionTwoToThree(ctx, tx, entropy); err != nil {
				return fmt.Errorf("migrate database version 2 to 3: %w", err)
			}
		case 3:
			if err := migrateVersionThreeToFour(ctx, tx); err != nil {
				return fmt.Errorf("migrate database version 3 to 4: %w", err)
			}
		default:
			return fmt.Errorf("no ordered migration from database version %d", version)
		}
		version++
	}

	if _, err := tx.ExecContext(ctx, "PRAGMA application_id = "+strconv.Itoa(ApplicationID)); err != nil {
		return fmt.Errorf("record database application id: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA user_version = "+strconv.Itoa(CurrentSchemaVersion)); err != nil {
		return fmt.Errorf("record database schema version: %w", err)
	}
	if err := validateKnownSchema(ctx, tx, DatabaseCurrent); err != nil {
		return fmt.Errorf("validate migrated schema: %w", err)
	}
	if err := validateIdentity(ctx, tx); err != nil {
		return err
	}
	if err := validateForeignKeyData(ctx, tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema migration: %w", err)
	}
	return nil
}

func validateIdentity(ctx context.Context, queryer schemaQuerier) error {
	var applicationID int
	if err := queryer.QueryRowContext(ctx, "PRAGMA application_id").Scan(&applicationID); err != nil {
		return fmt.Errorf("verify database application id: %w", err)
	}
	if applicationID != ApplicationID {
		return fmt.Errorf("database application id is %d after migration; expected %d", applicationID, ApplicationID)
	}
	var version int
	if err := queryer.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("verify database schema version: %w", err)
	}
	if version != CurrentSchemaVersion {
		return fmt.Errorf("database schema version is %d after migration; expected %d", version, CurrentSchemaVersion)
	}
	return nil
}

func validateKnownSchema(ctx context.Context, queryer schemaQuerier, kind DatabaseKind) error {
	expected, err := expectedCurrentSchema()
	if err != nil {
		return fmt.Errorf("build canonical schema: %w", err)
	}
	switch kind {
	case DatabaseCurrent:
	case DatabaseLegacyUnversioned, DatabasePhaseOneUnidentified, DatabaseVersionTwo, DatabaseVersionThree:
		// Historical layouts must not contain auth tables. Only version 3 has
		// the identity table. Copy rather than mutate the shared cache.
		historical := schemaSnapshot{
			Objects: make(map[string]schemaObject),
			Tables:  make(map[string]tableSchema),
		}
		for key, object := range expected.Objects {
			_, authTable := authSchemaTables[object.TableName]
			if !authTable && (object.TableName != "backend_instance" || kind == DatabaseVersionThree) {
				historical.Objects[key] = object
			}
		}
		for name, table := range expected.Tables {
			_, authTable := authSchemaTables[name]
			if !authTable && (name != "backend_instance" || kind == DatabaseVersionThree) {
				historical.Tables[name] = table
			}
		}
		expected = historical
	default:
		return fmt.Errorf("no recognized schema layout for %q", kind)
	}
	actual, err := loadSchemaSnapshot(ctx, queryer)
	if err != nil {
		return err
	}
	legacy := kind == DatabaseLegacyUnversioned
	if err := compareObjects(expected, actual, legacy); err != nil {
		return err
	}
	if err := compareTables(expected, actual, legacy); err != nil {
		return err
	}
	if kind == DatabaseCurrent || kind == DatabaseVersionThree {
		_, err := readBackendInstanceID(ctx, queryer)
		return err
	}
	return nil
}

func expectedCurrentSchema() (schemaSnapshot, error) {
	canonicalSchema.Do(func() {
		db, err := sql.Open("sqlite3", ":memory:")
		if err != nil {
			canonicalSchema.err = err
			return
		}
		db.SetMaxOpenConns(1)
		defer func() {
			if closeErr := db.Close(); closeErr != nil {
				canonicalSchema.err = errors.Join(canonicalSchema.err, closeErr)
			}
		}()
		tx, err := db.BeginTx(context.Background(), nil)
		if err != nil {
			canonicalSchema.err = err
			return
		}
		defer tx.Rollback()
		if err := createJunctionTableSchema(context.Background(), tx); err != nil {
			canonicalSchema.err = err
			return
		}
		if err := migrateColumns(context.Background(), tx); err != nil {
			canonicalSchema.err = err
			return
		}
		if err := createBackendInstanceSchema(context.Background(), tx); err != nil {
			canonicalSchema.err = err
			return
		}
		if err := migrateVersionThreeToFour(context.Background(), tx); err != nil {
			canonicalSchema.err = err
			return
		}
		canonicalSchema.snapshot, canonicalSchema.err = loadSchemaSnapshot(context.Background(), tx)
	})
	return canonicalSchema.snapshot, canonicalSchema.err
}

func loadSchemaSnapshot(ctx context.Context, queryer schemaQuerier) (schemaSnapshot, error) {
	objects, err := loadSchemaObjects(ctx, queryer)
	if err != nil {
		return schemaSnapshot{}, err
	}
	snapshot := schemaSnapshot{
		Objects: objects,
		Tables:  make(map[string]tableSchema),
	}
	for _, object := range objects {
		if object.ObjectType != "table" {
			continue
		}
		table, err := loadTableSchema(ctx, queryer, object.Name, objects)
		if err != nil {
			return schemaSnapshot{}, err
		}
		snapshot.Tables[object.Name] = table
	}
	return snapshot, nil
}

func loadSchemaObjects(ctx context.Context, queryer schemaQuerier) (map[string]schemaObject, error) {
	// GLOB treats '_' literally; LIKE would also hide user objects named sqlitex_*.
	rows, err := queryer.QueryContext(ctx, `
		SELECT type, name, tbl_name, COALESCE(sql, '')
		FROM sqlite_schema
		WHERE type IN ('table', 'index', 'view', 'trigger')
			AND name NOT GLOB 'sqlite_*'
		ORDER BY type, name
	`)
	if err != nil {
		return nil, fmt.Errorf("inspect database schema objects: %w", err)
	}
	defer rows.Close()
	objects := make(map[string]schemaObject)
	for rows.Next() {
		var object schemaObject
		if err := rows.Scan(&object.ObjectType, &object.Name, &object.TableName, &object.SQL); err != nil {
			return nil, fmt.Errorf("scan database schema object: %w", err)
		}
		objects[objectKey(object.ObjectType, object.Name)] = object
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate database schema objects: %w", err)
	}
	return objects, nil
}

func loadTableSchema(ctx context.Context, queryer schemaQuerier, tableName string, objects map[string]schemaObject) (tableSchema, error) {
	var table tableSchema
	columnRows, err := queryer.QueryContext(ctx, `
		SELECT name, type, "notnull", dflt_value, pk, hidden
		FROM pragma_table_xinfo(?)
		ORDER BY cid
	`, tableName)
	if err != nil {
		return tableSchema{}, fmt.Errorf("inspect columns for %s: %w", tableName, err)
	}
	for columnRows.Next() {
		var column columnSchema
		if err := columnRows.Scan(
			&column.Name,
			&column.TypeName,
			&column.NotNull,
			&column.Default,
			&column.PrimaryKey,
			&column.Hidden,
		); err != nil {
			columnRows.Close()
			return tableSchema{}, fmt.Errorf("scan columns for %s: %w", tableName, err)
		}
		table.Columns = append(table.Columns, column)
	}
	if err := columnRows.Err(); err != nil {
		columnRows.Close()
		return tableSchema{}, fmt.Errorf("iterate columns for %s: %w", tableName, err)
	}
	if err := columnRows.Close(); err != nil {
		return tableSchema{}, fmt.Errorf("close columns for %s: %w", tableName, err)
	}

	foreignKeyRows, err := queryer.QueryContext(ctx, `
		SELECT seq, "table", "from", "to", on_update, on_delete, match
		FROM pragma_foreign_key_list(?)
		ORDER BY id, seq
	`, tableName)
	if err != nil {
		return tableSchema{}, fmt.Errorf("inspect foreign keys for %s: %w", tableName, err)
	}
	for foreignKeyRows.Next() {
		var foreignKey foreignKeySchema
		if err := foreignKeyRows.Scan(
			&foreignKey.Sequence,
			&foreignKey.ParentTable,
			&foreignKey.FromColumn,
			&foreignKey.ParentColumn,
			&foreignKey.OnUpdate,
			&foreignKey.OnDelete,
			&foreignKey.Match,
		); err != nil {
			foreignKeyRows.Close()
			return tableSchema{}, fmt.Errorf("scan foreign keys for %s: %w", tableName, err)
		}
		table.ForeignKeys = append(table.ForeignKeys, foreignKey)
	}
	if err := foreignKeyRows.Err(); err != nil {
		foreignKeyRows.Close()
		return tableSchema{}, fmt.Errorf("iterate foreign keys for %s: %w", tableName, err)
	}
	if err := foreignKeyRows.Close(); err != nil {
		return tableSchema{}, fmt.Errorf("close foreign keys for %s: %w", tableName, err)
	}

	indexRows, err := queryer.QueryContext(ctx, `
		SELECT name, "unique", origin, partial
		FROM pragma_index_list(?)
		ORDER BY name
	`, tableName)
	if err != nil {
		return tableSchema{}, fmt.Errorf("inspect indexes for %s: %w", tableName, err)
	}
	for indexRows.Next() {
		var index indexSchema
		if err := indexRows.Scan(&index.Name, &index.Unique, &index.Origin, &index.Partial); err != nil {
			indexRows.Close()
			return tableSchema{}, fmt.Errorf("scan indexes for %s: %w", tableName, err)
		}
		if object, exists := objects[objectKey("index", index.Name)]; exists {
			index.Predicate = indexPredicate(object.SQL)
		}
		columns, err := loadIndexColumns(ctx, queryer, index.Name)
		if err != nil {
			indexRows.Close()
			return tableSchema{}, err
		}
		index.Columns = columns
		table.Indexes = append(table.Indexes, index)
	}
	if err := indexRows.Err(); err != nil {
		indexRows.Close()
		return tableSchema{}, fmt.Errorf("iterate indexes for %s: %w", tableName, err)
	}
	if err := indexRows.Close(); err != nil {
		return tableSchema{}, fmt.Errorf("close indexes for %s: %w", tableName, err)
	}
	return table, nil
}

func loadIndexColumns(ctx context.Context, queryer schemaQuerier, indexName string) ([]indexColumnSchema, error) {
	rows, err := queryer.QueryContext(ctx, `
		SELECT name, "desc", coll
		FROM pragma_index_xinfo(?)
		WHERE key = 1
		ORDER BY seqno
	`, indexName)
	if err != nil {
		return nil, fmt.Errorf("inspect index columns for %s: %w", indexName, err)
	}
	defer rows.Close()
	var columns []indexColumnSchema
	for rows.Next() {
		var column indexColumnSchema
		if err := rows.Scan(&column.Name, &column.Descending, &column.Collation); err != nil {
			return nil, fmt.Errorf("scan index columns for %s: %w", indexName, err)
		}
		columns = append(columns, column)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate index columns for %s: %w", indexName, err)
	}
	return columns, nil
}

func compareObjects(expected schemaSnapshot, actual schemaSnapshot, legacy bool) error {
	expectedObjects := make(map[string]schemaObject)
	for key, object := range expected.Objects {
		if legacy && isLegacyExcludedObject(object) {
			continue
		}
		expectedObjects[key] = object
	}
	for _, key := range sortedObjectKeys(actual.Objects) {
		actualObject := actual.Objects[key]
		expectedObject, exists := expectedObjects[key]
		if !exists {
			return fmt.Errorf("unknown schema %s %q is not part of the recognized application layout", actualObject.ObjectType, actualObject.Name)
		}
		if actualObject.TableName != expectedObject.TableName {
			return fmt.Errorf(
				"schema %s %q belongs to table %q; expected %q",
				actualObject.ObjectType,
				actualObject.Name,
				actualObject.TableName,
				expectedObject.TableName,
			)
		}
		if actualObject.ObjectType == "trigger" && normalizeDefinition(actualObject.SQL) != normalizeDefinition(expectedObject.SQL) {
			return fmt.Errorf("trigger %q does not implement the required queue repair behavior", actualObject.Name)
		}
	}
	for _, key := range sortedObjectKeys(expectedObjects) {
		if _, exists := actual.Objects[key]; !exists {
			object := expectedObjects[key]
			return fmt.Errorf("required schema %s %q is missing", object.ObjectType, object.Name)
		}
	}
	return nil
}

func compareTables(expected schemaSnapshot, actual schemaSnapshot, legacy bool) error {
	tableNames := make([]string, 0, len(expected.Tables))
	for tableName := range expected.Tables {
		if legacy {
			if _, excluded := legacyExcludedTables[tableName]; excluded {
				continue
			}
		}
		tableNames = append(tableNames, tableName)
	}
	sort.Strings(tableNames)
	for _, tableName := range tableNames {
		expectedTable := expected.Tables[tableName]
		actualTable, exists := actual.Tables[tableName]
		if !exists {
			return fmt.Errorf("required table %q is missing", tableName)
		}
		if err := compareColumns(tableName, expectedTable.Columns, actualTable.Columns, legacy); err != nil {
			return err
		}
		if err := compareForeignKeys(tableName, expectedTable.ForeignKeys, actualTable.ForeignKeys); err != nil {
			return err
		}
		if err := compareIndexes(tableName, expectedTable.Indexes, actualTable.Indexes); err != nil {
			return err
		}
		_, constrained := checkConstrainedTables[tableName]
		_, authTable := authSchemaTables[tableName]
		if constrained || authTable {
			expectedSQL := expected.Objects[objectKey("table", tableName)].SQL
			actualSQL := actual.Objects[objectKey("table", tableName)].SQL
			if normalizeDefinition(expectedSQL) != normalizeDefinition(actualSQL) {
				if authTable {
					return fmt.Errorf("table %q does not contain the required auth constraints", tableName)
				}
				if tableName == "backend_instance" {
					return fmt.Errorf("table %q does not contain the required backend identity constraints", tableName)
				}
				return fmt.Errorf("table %q does not contain the required queue constraints", tableName)
			}
		}
	}
	return nil
}

func compareColumns(tableName string, expected []columnSchema, actual []columnSchema, legacy bool) error {
	expectedByName := make(map[string]columnSchema)
	for _, column := range expected {
		if legacy && tableName == "songs" && column.Name == "play_count" {
			continue
		}
		expectedByName[column.Name] = column
	}
	actualByName := make(map[string]columnSchema)
	for _, column := range actual {
		actualByName[column.Name] = column
	}
	if len(actualByName) != len(expectedByName) {
		return fmt.Errorf("table %q has %d columns; expected %d", tableName, len(actualByName), len(expectedByName))
	}
	columnNames := make([]string, 0, len(expectedByName))
	for name := range expectedByName {
		columnNames = append(columnNames, name)
	}
	sort.Strings(columnNames)
	for _, name := range columnNames {
		expectedColumn := expectedByName[name]
		actualColumn, exists := actualByName[name]
		if !exists {
			return fmt.Errorf("required column %s.%s is missing", tableName, name)
		}
		if !strings.EqualFold(actualColumn.TypeName, expectedColumn.TypeName) ||
			actualColumn.NotNull != expectedColumn.NotNull ||
			actualColumn.PrimaryKey != expectedColumn.PrimaryKey ||
			actualColumn.Hidden != expectedColumn.Hidden ||
			!equalDefault(actualColumn.Default, expectedColumn.Default) {
			return fmt.Errorf(
				"column %s.%s has type=%q notnull=%d default=%q pk=%d hidden=%d; expected type=%q notnull=%d default=%q pk=%d hidden=%d",
				tableName,
				name,
				actualColumn.TypeName,
				actualColumn.NotNull,
				nullStringValue(actualColumn.Default),
				actualColumn.PrimaryKey,
				actualColumn.Hidden,
				expectedColumn.TypeName,
				expectedColumn.NotNull,
				nullStringValue(expectedColumn.Default),
				expectedColumn.PrimaryKey,
				expectedColumn.Hidden,
			)
		}
	}
	return nil
}

func compareForeignKeys(tableName string, expected []foreignKeySchema, actual []foreignKeySchema) error {
	expectedSignatures := foreignKeySignatures(expected)
	actualSignatures := foreignKeySignatures(actual)
	if !stringSlicesEqual(expectedSignatures, actualSignatures) {
		return fmt.Errorf("table %q foreign keys are %v; expected %v", tableName, actualSignatures, expectedSignatures)
	}
	return nil
}

func foreignKeySignatures(keys []foreignKeySchema) []string {
	signatures := make([]string, 0, len(keys))
	for _, key := range keys {
		signatures = append(signatures, strings.Join([]string{
			strconv.Itoa(key.Sequence),
			key.ParentTable,
			key.FromColumn,
			key.ParentColumn,
			strings.ToUpper(key.OnUpdate),
			strings.ToUpper(key.OnDelete),
			strings.ToUpper(key.Match),
		}, "\x00"))
	}
	sort.Strings(signatures)
	return signatures
}

func compareIndexes(tableName string, expected []indexSchema, actual []indexSchema) error {
	expectedNamed, expectedAutomatic := partitionIndexes(expected)
	actualNamed, actualAutomatic := partitionIndexes(actual)
	if len(expectedNamed) != len(actualNamed) {
		return fmt.Errorf("table %q has %d named indexes; expected %d", tableName, len(actualNamed), len(expectedNamed))
	}
	indexNames := make([]string, 0, len(expectedNamed))
	for name := range expectedNamed {
		indexNames = append(indexNames, name)
	}
	sort.Strings(indexNames)
	for _, name := range indexNames {
		expectedIndex := expectedNamed[name]
		actualIndex, exists := actualNamed[name]
		if !exists {
			return fmt.Errorf("required index %q on table %q is missing", name, tableName)
		}
		if !equalIndex(expectedIndex, actualIndex) {
			return fmt.Errorf("index %q on table %q has columns, uniqueness, ordering, or partial predicate different from the required definition", name, tableName)
		}
	}
	expectedSignatures := automaticIndexSignatures(expectedAutomatic)
	actualSignatures := automaticIndexSignatures(actualAutomatic)
	if !stringSlicesEqual(expectedSignatures, actualSignatures) {
		return fmt.Errorf("table %q unique and primary-key indexes are %v; expected %v", tableName, actualSignatures, expectedSignatures)
	}
	return nil
}

func partitionIndexes(indexes []indexSchema) (map[string]indexSchema, []indexSchema) {
	named := make(map[string]indexSchema)
	var automatic []indexSchema
	for _, index := range indexes {
		if index.Origin == "c" {
			named[index.Name] = index
			continue
		}
		automatic = append(automatic, index)
	}
	return named, automatic
}

func automaticIndexSignatures(indexes []indexSchema) []string {
	signatures := make([]string, 0, len(indexes))
	for _, index := range indexes {
		signatures = append(signatures, indexSignature(index, false))
	}
	sort.Strings(signatures)
	return signatures
}

func equalIndex(expected indexSchema, actual indexSchema) bool {
	return indexSignature(expected, true) == indexSignature(actual, true)
}

func indexSignature(index indexSchema, includeName bool) string {
	parts := []string{
		strconv.Itoa(index.Unique),
		index.Origin,
		strconv.Itoa(index.Partial),
		index.Predicate,
	}
	if includeName {
		parts = append([]string{index.Name}, parts...)
	}
	for _, column := range index.Columns {
		parts = append(parts,
			nullStringValue(column.Name),
			strconv.Itoa(column.Descending),
			nullStringValue(column.Collation),
		)
	}
	return strings.Join(parts, "\x00")
}

func equalDefault(first sql.NullString, second sql.NullString) bool {
	if first.Valid != second.Valid {
		return false
	}
	if !first.Valid {
		return true
	}
	return normalizeDefinition(first.String) == normalizeDefinition(second.String)
}

func nullStringValue(value sql.NullString) string {
	if !value.Valid {
		return "<null>"
	}
	return value.String
}

func isLegacyExcludedObject(object schemaObject) bool {
	_, excluded := legacyExcludedTables[object.TableName]
	return excluded
}

func sortedObjectKeys(objects map[string]schemaObject) []string {
	keys := make([]string, 0, len(objects))
	for key := range objects {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func objectKey(objectType string, name string) string {
	return objectType + "\x00" + name
}

func indexPredicate(definition string) string {
	normalized := normalizeDefinition(definition)
	whereIndex := strings.Index(normalized, "where")
	if whereIndex < 0 {
		return ""
	}
	return normalized[whereIndex+len("where"):]
}

func normalizeDefinition(definition string) string {
	characters := []rune(definition)
	var builder strings.Builder
	builder.Grow(len(definition))
	var closingQuote rune
	for index := 0; index < len(characters); index++ {
		character := characters[index]
		if closingQuote != 0 {
			builder.WriteRune(character)
			if character == closingQuote {
				if index+1 < len(characters) && characters[index+1] == closingQuote {
					index++
					builder.WriteRune(characters[index])
				} else {
					closingQuote = 0
				}
			}
			continue
		}
		switch character {
		case '\'', '"', '`':
			closingQuote = character
			builder.WriteRune(character)
			continue
		case '[':
			closingQuote = ']'
			builder.WriteRune(character)
			continue
		}
		if unicode.IsSpace(character) {
			continue
		}
		builder.WriteRune(unicode.ToLower(character))
	}
	normalized := strings.TrimSuffix(builder.String(), ";")
	return normalized
}

func validateForeignKeyData(ctx context.Context, queryer schemaQuerier) error {
	rows, err := queryer.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("check migrated foreign keys: %w", err)
	}
	if rows.Next() {
		var table string
		var rowID sql.NullInt64
		var parent string
		var foreignKeyID int
		if scanErr := rows.Scan(&table, &rowID, &parent, &foreignKeyID); scanErr != nil {
			rows.Close()
			return fmt.Errorf("read foreign key violation: %w", scanErr)
		}
		rows.Close()
		return fmt.Errorf("foreign key violation after migration: table=%s row=%v parent=%s constraint=%d", table, rowID, parent, foreignKeyID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate foreign key check: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close foreign key check: %w", err)
	}
	return nil
}

func stringSlicesEqual(first []string, second []string) bool {
	if len(first) != len(second) {
		return false
	}
	for index := range first {
		if first[index] != second[index] {
			return false
		}
	}
	return true
}
