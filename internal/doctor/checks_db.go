package doctor

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// maxIntegrityBytes is the database size at or below which the full integrity_check is cheap enough to
// run by default; larger databases get quick_check unless Options.Deep asks for the full scan (O-01).
const maxIntegrityBytes = 64 << 20

// dbCheck opens the control database read-only, runs an integrity check, and compares the recorded
// schema_migrations with the migrations this binary ships. It returns the check plus the open handle so
// the provider check can reuse it.
func (e *env) dbCheck(ctx context.Context, cfgErr error) (Check, dbHandle) {
	if cfgErr != nil {
		return check("db", "Database", StatusSkip, "Instance paths unavailable.", "Fix the config check first."), nil
	}
	paths, err := e.paths()
	if err != nil {
		return check("db", "Database", StatusSkip, err.Error(), "Fix the config check first."), nil
	}
	info, err := e.fs.Stat(paths.DBPath())
	if errorsIsNotFound(err) {
		return check("db", "Database", StatusSkip, paths.DBPath()+" does not exist yet",
			"Start the server once (smush serve) to create and migrate it."), nil
	}
	if err != nil {
		return check("db", "Database", StatusFail, err.Error(), "Check permissions on "+paths.DBPath()+"."), nil
	}
	db, err := e.openDB(ctx, paths.DBPath())
	if err != nil {
		return check("db", "Database", StatusFail, "open: "+firstLine(err.Error()),
			"Check that another instance is not holding the single-writer lock (S-02) and that the file is readable."), nil
	}

	pragmas := []string{"quick_check"}
	if e.opts.Deep || info.Size() <= maxIntegrityBytes {
		pragmas = []string{"integrity_check"}
	}
	var failed []string
	for _, p := range pragmas {
		value, ok, err := db.Scalar(ctx, `PRAGMA `+p)
		if err != nil {
			_ = db.Close()
			return check("db", "Database", StatusFail, fmt.Sprintf("PRAGMA %s: %v", p, err),
				"Run the check by hand with sqlite3, and restore from backup if it reports damage."), nil
		}
		if !ok || firstLine(value) != "ok" {
			failed = append(failed, fmt.Sprintf("PRAGMA %s: %s", p, firstLine(value)))
		}
	}
	if len(failed) > 0 {
		_ = db.Close()
		return check("db", "Database", StatusFail, strings.Join(failed, "; "),
			"Stop the server and restore "+paths.DBPath()+" from backup (with its -wal/-shm siblings, if any)."), nil
	}

	schema, status, remedy := e.schemaCheck(ctx, db)
	detail := fmt.Sprintf("%s (%d bytes); PRAGMA %s ok; %s", paths.DBPath(), info.Size(), pragmas[0], schema)
	return check("db", "Database", status, detail, remedy), db
}

// schemaCheck compares recorded migrations with the embedded ones and returns the detail line the db
// check shows plus the status and remedy it should carry.
func (e *env) schemaCheck(ctx context.Context, db dbHandle) (detail, status, remedy string) {
	applied, err := db.Column(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		if isMissingTable(err) {
			return "no schema_migrations table", StatusFail,
				"This database was not created by Smush or its first migration is missing; point --home at the right instance."
		}
		return "schema_migrations: " + firstLine(err.Error()), StatusFail,
			"Run PRAGMA integrity_check by hand and restore from backup if it reports damage."
	}
	want, err := e.migList()
	if err != nil {
		return "embedded migration list unavailable: " + firstLine(err.Error()), StatusFail,
			"This binary carries no migrations; rebuild from a clean checkout."
	}
	set := make(map[string]bool, len(applied))
	for _, v := range applied {
		set[v] = true
	}
	var pending []string
	for _, v := range want {
		if !set[v] {
			pending = append(pending, v)
		}
	}
	known := make(map[string]bool, len(want))
	for _, v := range want {
		known[v] = true
	}
	var unknown []string
	for _, v := range applied {
		if !known[v] {
			unknown = append(unknown, v)
		}
	}
	sort.Strings(unknown)
	if len(unknown) > 0 {
		return "schema versions this binary does not know: " + strings.Join(unknown, ", "), StatusFail,
			"The database was migrated by a newer smush; run that binary or restore an older backup."
	}
	if len(pending) > 0 {
		return fmt.Sprintf("%d of %d migrations pending: %s", len(pending), len(want), strings.Join(pending, ", ")), StatusWarn,
			"Start the server (smush serve applies migrations at boot) or upgrade this binary."
	}
	head := "(none)"
	for _, v := range applied {
		if v > head {
			head = v
		}
	}
	return fmt.Sprintf("schema %s (%d migration(s) applied)", head, len(applied)), StatusOK, ""
}

// providerCheck counts configured providers (O-01 "providers"). With Options.Network it additionally
// probes each provider base URL for reachability; probes never send credentials or secret names.
func (e *env) providerCheck(ctx context.Context, db dbHandle, cfgErr error) Check {
	if cfgErr != nil {
		return check("providers", "LLM/STT providers", StatusSkip, "Instance paths unavailable.", "Fix the config check first.")
	}
	if db == nil {
		return check("providers", "LLM/STT providers", StatusSkip, "Database unavailable.", "Fix the db check first.")
	}
	list, err := e.listProv(ctx, db)
	if err != nil {
		return check("providers", "LLM/STT providers", StatusFail, firstLine(err.Error()),
			"Read the provider list in the console Connections page to see the stored records.")
	}
	if len(list) == 0 {
		return check("providers", "LLM/STT providers", StatusOK, "0 configured", "")
	}
	if !e.opts.Network {
		return check("providers", "LLM/STT providers", StatusOK,
			fmt.Sprintf("%d configured: %s (not probed; run doctor --network to probe base URLs)", len(list), aliasList(list)), "")
	}
	var unreachable, missing []string
	for _, p := range list {
		if p.BaseURL == "" {
			missing = append(missing, p.Alias)
			continue
		}
		if err := e.dialProviderURL(ctx, p.BaseURL); err != nil {
			unreachable = append(unreachable, p.Alias+" ("+firstLine(err.Error())+")")
		}
	}
	detail := fmt.Sprintf("%d configured: %s", len(list), aliasList(list))
	if len(unreachable) > 0 {
		return check("providers", "LLM/STT providers", StatusWarn,
			detail+"; unreachable: "+strings.Join(unreachable, ", "),
			"Check base_url, DNS and outbound routing on the server host; firewall behavior was not measured.")
	}
	if len(missing) > 0 {
		return check("providers", "LLM/STT providers", StatusWarn,
			detail+"; no base_url (driver default endpoint): "+strings.Join(missing, ", "),
			"Set base_url on those providers so doctor can probe it.")
	}
	return check("providers", "LLM/STT providers", StatusOK, detail+"; every base URL answered", "")
}

func aliasList(list []provider) string {
	names := make([]string, 0, len(list))
	for _, p := range list {
		kind := p.Kind
		if kind == "" {
			kind = "?"
		}
		names = append(names, p.Alias+"("+kind+")")
	}
	return strings.Join(names, ", ")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}

func isMissingTable(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "schema_migrations") && strings.Contains(msg, "no such table")
}
