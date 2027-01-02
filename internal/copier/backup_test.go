package copier

import (
	"context"
	"encoding/csv"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/aryeko/meltedfunnel/internal/backup"
	"github.com/aryeko/meltedfunnel/internal/clickhouse"
	"github.com/aryeko/meltedfunnel/internal/clickhouse/clickhousetest"
	"github.com/aryeko/meltedfunnel/internal/metrics"
	"github.com/aryeko/meltedfunnel/internal/postgres/postgrestest"
)

// openWithBackups returns databases with a folder for backups, and a connection to ClickHouse.
func openWithBackups(t *testing.T) (*databases, driver.Conn) {
	t.Helper()
	shared := os.Getenv("TEST_BACKUP_DIR")
	if shared == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_BACKUP_DIR is not set, so this would test nothing")
		}
		t.Skip("TEST_BACKUP_DIR is not set; run make test")
	}
	d := open(t, postgrestest.NewDatabase(t))
	url := clickhousetest.NewDatabase(t)
	var err error
	if d.to, err = clickhouse.Open(url, 6, metrics.New()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.to.Close)
	name := uuid.New().String()
	folder := &backup.Folder{Path: filepath.Join(shared, name), OnDisk: path.Join(filepath.Base(shared), name), Shared: true}
	if err := os.Mkdir(folder.Path, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(folder.Path, 0o777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(folder.Path); err != nil {
			t.Error(err)
		}
	})
	d.worker.To, d.worker.Backups = d.to, folder
	if err := d.from.EnsureProject(t.Context(), "Development", "token", "key"); err != nil {
		t.Fatal(err)
	}
	return d, clickhousetest.Connect(t, url)
}

// backUp asks for a backup, once the worker listens.
func (d *databases) backUp(t *testing.T) string {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		name, err := d.worker.BackUp(t.Context())
		if err == nil {
			return name
		}
		if !errors.Is(err, ErrNotCopying) || time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
}

func (d *databases) finished(t *testing.T) []backup.Backup {
	t.Helper()
	all, err := d.worker.Backups.List()
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// restored returns the value of an expression over a table in a backup.
func (d *databases) restored(t *testing.T, db driver.Conn, name, table, sql string) (value string) {
	t.Helper()
	copied := "restored_" + table
	if err := db.Exec(t.Context(), "DROP TABLE IF EXISTS "+copied+" SYNC"); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(t.Context(), "RESTORE TABLE meltedfunnel."+table+" AS "+currentDatabase(t, db)+"."+copied+
		" FROM Disk('backups', '"+path.Join(d.worker.Backups.OnDisk, name, backup.ClickHouseFile)+"') FORMAT Null"); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(t.Context(), "SELECT toString("+sql+") FROM "+copied+" SETTINGS apply_deleted_mask = 0").Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func currentDatabase(t *testing.T, db driver.Conn) (name string) {
	t.Helper()
	if err := db.QueryRow(t.Context(), "SELECT currentDatabase()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	return name
}

// table reads a table of Postgres from a backup, without the names of its columns.
func (d *databases) table(t *testing.T, name, table string) (columns []string, rows [][]string) {
	t.Helper()
	file, err := os.Open(filepath.Join(d.worker.Backups.Path, name, backup.PostgresDir, table+".csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	all, err := csv.NewReader(file).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return all[0], all[1:]
}

// Events and logins arrive all the time. Each backup must still have both databases as they were
// at one moment.
func TestBacksUpWhileEventsArrive(t *testing.T) {
	d, db := openWithBackups(t)
	d.insertPeople(t)
	stop := d.start(t)
	defer stop()
	ctx, cancel := context.WithCancel(t.Context())
	var sending sync.WaitGroup
	sending.Go(func() {
		for i := 0; ctx.Err() == nil; i++ {
			d.insert(t, append(events(200, september, time.Hour), login(1, "gil", "phone-"+uuid.New().String(), i%60)))
			time.Sleep(5 * time.Millisecond)
		}
	})
	defer sending.Wait()
	defer cancel()
	for range 3 {
		name := d.backUp(t)
		all := d.finished(t)
		about := all[len(all)-1]
		if about.Name != name || about.Nightly || about.Events == 0 {
			t.Errorf("made %s, but the newest is %+v", name, about)
		}
		columns, state := d.table(t, name, "copy_state")
		below := state[0][slices.Index(columns, "copied_below")]
		var want, got string
		if err := d.db.QueryRow(t.Context(), `SELECT concat_ws(' ', count(*), bit_xor(substring(uuid_send(uuid) FROM 9)::bigint))
			FROM events WHERE stored_xid < $1::text::xid8`, below).Scan(&want); err != nil {
			t.Fatal(err)
		}
		got = d.restored(t, db, name, "events_v2",
			"concat(toString(count()), ' ', toString(groupBitXor(reinterpretAsInt64(reverse(substring(UUIDStringToNum(toString(uuid)), 9))))))")
		if got != want {
			t.Errorf("%s has the events %s, but Postgres says %s", name, got, want)
		}
		if got := d.restored(t, db, name, "events_v2", "countIf(event = '$identify')"); got != strconv.Itoa(len(about.Logins)) {
			t.Errorf("%s names %d logins, but has %s, all from the last minute", name, len(about.Logins), got)
		}
		// A batch's logins are applied in the same transaction that counts it.
		columns, links := d.table(t, name, "person_links")
		id, n := slices.Index(columns, "distinct_id"), 0
		for _, l := range links {
			if strings.HasPrefix(l[id], "phone-") {
				n++
			}
		}
		if got := d.restored(t, db, name, "events_v2", "countIf(event = '$identify' AND distinct_id = 'gil')"); got != strconv.Itoa(n) {
			t.Errorf("%s has %s logins in ClickHouse, but Postgres has links for %d", name, got, n)
		}
	}
	for _, table := range []string{"sessions", "events"} {
		if matches, _ := filepath.Glob(filepath.Join(d.worker.Backups.Path, "*", "postgres", table+"*")); len(matches) > 0 {
			t.Errorf("the backup has %s", matches)
		}
	}
	d.expectNoClones(t, db)
}

func (d *databases) expectNoClones(t *testing.T, db driver.Conn) {
	t.Helper()
	var n uint64
	if err := db.QueryRow(t.Context(), "SELECT count() FROM system.databases WHERE name = currentDatabase() || '_frozen'").Scan(&n); err != nil || n > 0 {
		t.Errorf("%d databases with clones are left (%v)", n, err)
	}
}

// A backup at night must come after the wipe, or it would keep the people who were deleted.
func TestBacksUpAtNight(t *testing.T) {
	d, db := openWithBackups(t)
	d.insertPeople(t)
	d.worker.KeepBackups = 1
	stop := d.start(t)
	for deadline := time.Now().Add(20 * time.Second); len(d.finished(t)) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the first backup was not made at once")
		}
	}
	if _, err := d.from.RequestDeletion(t.Context(), 1, []string{"dan"}); err != nil {
		t.Fatal(err)
	}
	d.waitUntilHidden(t)
	if people, _, err := d.worker.Backups.Deleted(); err != nil || len(people) != 3 {
		t.Errorf("the list beside the backups has %d IDs, want Dan's 3 (%v)", len(people), err)
	}
	asked := d.backUp(t)
	if got := d.restored(t, db, asked, "events_v2", "countIf(distinct_id = 'dan')"); got == "0" {
		t.Error("hidden events are not in a backup, so the wipe needs not come first")
	}
	stop()

	// The next night.
	if _, err := d.db.Exec(t.Context(), `UPDATE copy_state SET wiped_at = now() - interval '2 days'`); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(d.worker.Backups.Path, d.finished(t)[0].Name)); err != nil {
		t.Fatal(err)
	}
	before := time.Now().AddDate(0, 0, -2)
	draft, err := d.worker.Backups.Create(before)
	if err != nil {
		t.Fatal(err)
	}
	if err := draft.Finish(backup.About{Nightly: true, MadeAt: before}); err != nil {
		t.Fatal(err)
	}
	stop = d.start(t)
	defer stop()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		all := d.finished(t)
		if len(all) == 2 && all[0].Name == asked && all[1].Nightly {
			if got := d.restored(t, db, all[1].Name, "events_v2", "countIf(project_id = 1 AND distinct_id IN ('dan', 'anon-1', 'anon-3'))"); got != "0" {
				t.Errorf("%s events of a deleted person are in the backup of the night", got)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the backups are %+v, want the one that was asked for and a new one", all)
		}
	}
}

// Whatever a stop leaves behind must not look like a backup, or be in the way of the next one.
func TestStopsDuringBackup(t *testing.T) {
	d, db := openWithBackups(t)
	d.insertPeople(t)
	d.worker.KeepBackups = 1
	// As after a crash: clones, and half a backup.
	if err := d.to.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := d.to.Freeze(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.worker.Backups.Create(time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	for after := time.Duration(0); after < 300*time.Millisecond; after += 40 * time.Millisecond {
		stop := d.start(t)
		time.Sleep(after)
		stop()
	}
	stop := d.start(t)
	defer stop()
	d.backUp(t)
	all := d.finished(t)
	entries, err := os.ReadDir(d.worker.Backups.Path)
	if err != nil || len(entries) != len(all)+1 { // and the list of deleted people
		t.Errorf("the folder has %v, but the backups are %+v (%v)", entries, all, err)
	}
	for _, b := range all {
		if got := d.restored(t, db, b.Name, "events_v2", "count()"); got != strconv.Itoa(int(b.Events)) {
			t.Errorf("%s has %s events, want %d", b.Name, got, b.Events)
		}
	}
	d.expectNoClones(t, db)
}

func TestBackupNeedsWorker(t *testing.T) {
	d, _ := openWithBackups(t)
	if _, err := d.worker.BackUp(t.Context()); !errors.Is(err, ErrNotCopying) {
		t.Errorf("got %v", err)
	}
	d.worker.Backups = nil
	if _, err := d.worker.BackUp(t.Context()); err == nil || errors.Is(err, ErrNotCopying) {
		t.Errorf("got %v", err)
	}
}
