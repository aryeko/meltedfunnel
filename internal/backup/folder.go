// Package backup keeps backups in a folder. Each has its own folder there, named by its time:
//
//	deleted-people          hashes of the IDs of deleted people, for every restore
//	2027-01-02T02-41-07/
//	  clickhouse.zip        the tables of ClickHouse
//	  postgres/*.csv        the tables of Postgres, without events
//	  about.json            what it holds
package backup

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	nameFormat = "2006-01-02T15-04-05"
	unfinished = ".unfinished" // ends the name of a backup that is being made
	aboutFile  = "about.json"

	// ClickHouseFile and PostgresDir are the parts of a backup.
	ClickHouseFile = "clickhouse.zip"
	PostgresDir    = "postgres"

	// Format changes when an older server could no longer restore a backup.
	Format = 1
)

// About describes a backup.
type About struct {
	Format  int           `json:"format"`
	Nightly bool          `json:"nightly"` // the server made it by itself, and deletes it later
	MadeAt  time.Time     `json:"made_at"`
	Events  uint64        `json:"events"`
	Months  []MonthEvents `json:"months"`

	// Someone who restores only Postgres applies the later logins in ClickHouse again. These are
	// the ones received from a time on that were applied already. All later ones were not.
	LoginsFrom time.Time `json:"logins_from"`
	Logins     []string  `json:"logins"` // uuids
}

// MonthEvents is how many events of a project are in one partition of ClickHouse.
type MonthEvents struct {
	ProjectID uint64 `json:"project_id"`
	Month     string `json:"month"` // such as 202612
	Events    uint64 `json:"events"`
}

// Folder is where backups are. ClickHouse must have the same folder as its disk "backups".
type Folder struct {
	Path string
	// OnDisk is the folder's path on that disk, if it is not the whole disk.
	OnDisk string
	// Shared lets every user of the machine write to backups. Without it, ClickHouse must run as
	// the same user as the server.
	Shared bool

	deleted sync.Mutex // held while the list of deleted people is changed
}

// Draft is a backup that is being made.
type Draft struct {
	Name string // once it is finished

	folder *Folder
}

// Create starts a backup, and deletes what is left of one that was never finished. Only one
// server may make backups at a time.
func (f *Folder) Create(at time.Time) (*Draft, error) {
	old, err := filepath.Glob(filepath.Join(f.Path, "*"+unfinished))
	if err != nil {
		return nil, err
	}
	for _, left := range old {
		if err := os.RemoveAll(left); err != nil {
			return nil, err
		}
	}
	d := &Draft{folder: f}
	for { // names have whole seconds, and there can be a backup from this one
		d.Name = at.UTC().Format(nameFormat)
		_, err := os.Stat(filepath.Join(f.Path, d.Name))
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return nil, err
		}
		at = at.Add(time.Second)
	}
	if err := os.MkdirAll(d.Path(PostgresDir), 0o700); err != nil {
		return nil, err
	}
	if f.Shared {
		err = os.Chmod(d.Path(""), 0o777)
	}
	return d, err
}

// Path returns where a part of the backup goes.
func (d *Draft) Path(part string) string {
	return filepath.Join(d.folder.Path, d.Name+unfinished, part)
}

// OnDisk returns the same for ClickHouse, as a path on its disk.
func (d *Draft) OnDisk(part string) string {
	return path.Join(d.folder.OnDisk, d.Name+unfinished, part)
}

// Finish gives the backup its name. Before that, nothing takes it for a complete one.
func (d *Draft) Finish(about About) error {
	about.Format = Format
	data, err := json.Marshal(about)
	if err != nil {
		return err
	}
	if err := writeFile(d.Path(aboutFile), data); err != nil {
		return err
	}
	for _, dir := range []string{PostgresDir, ""} {
		if err := syncDir(d.Path(dir)); err != nil {
			return err
		}
	}
	if err := os.Rename(d.Path(""), filepath.Join(d.folder.Path, d.Name)); err != nil {
		return err
	}
	return syncDir(d.folder.Path)
}

// Discard deletes the backup if it is not finished.
func (d *Draft) Discard() error { return os.RemoveAll(d.Path("")) }

// Backup is a finished backup.
type Backup struct {
	Name string
	About
}

// List returns all finished backups, the oldest first. It skips what it can't read, such as
// other things that someone put into the folder.
func (f *Folder) List() ([]Backup, error) {
	entries, err := os.ReadDir(f.Path) // sorted by name, and so by time
	if err != nil {
		return nil, err
	}
	var all []Backup
	for _, e := range entries {
		if _, err := time.Parse(nameFormat, e.Name()); err != nil {
			continue
		}
		b := Backup{Name: e.Name()}
		data, err := os.ReadFile(filepath.Join(f.Path, e.Name(), aboutFile))
		if err == nil {
			err = json.Unmarshal(data, &b.About)
		}
		if err != nil {
			slog.Warn("skipped a backup that can't be read", "backup", e.Name(), "error", err)
			continue
		}
		all = append(all, b)
	}
	return all, nil
}

// Open returns a finished backup by its name.
func (f *Folder) Open(name string) (Backup, error) {
	all, err := f.List()
	if err != nil {
		return Backup{}, err
	}
	i := slices.IndexFunc(all, func(b Backup) bool { return b.Name == name })
	if i < 0 {
		return Backup{}, fmt.Errorf("there is no backup %q", name)
	}
	if all[i].Format > Format {
		return Backup{}, fmt.Errorf("the backup %s is from a newer version of the server", name)
	}
	return all[i], nil
}

// Table opens a table of Postgres in a finished backup.
func (f *Folder) Table(name, table string) (*os.File, error) {
	return os.Open(filepath.Join(f.Path, name, PostgresDir, table+".csv"))
}

// Prune deletes all nightly backups except the newest ones. Backups that someone asked for stay.
func (f *Folder) Prune(keep int) error {
	all, err := f.List()
	if err != nil {
		return err
	}
	all = slices.DeleteFunc(all, func(b Backup) bool { return !b.Nightly })
	for _, b := range all[:max(len(all)-keep, 0)] {
		// Under another name first, so that half a backup never looks like a whole one.
		old := filepath.Join(f.Path, b.Name)
		if err := os.Rename(old, old+unfinished); err != nil {
			return err
		}
		if err := os.RemoveAll(old + unfinished); err != nil {
			return err
		}
		slog.Info("deleted an old backup", "backup", b.Name)
	}
	return nil
}

// writeFile replaces a file, and returns once it is on the disk.
func writeFile(name string, data []byte) error {
	temporary := name + ".new"
	file, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(temporary, name); err != nil {
		return err
	}
	return syncDir(filepath.Dir(name))
}

func syncDir(name string) error {
	dir, err := os.Open(strings.TrimSuffix(name, "/"))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
