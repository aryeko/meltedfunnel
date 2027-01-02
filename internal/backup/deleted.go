package backup

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	deletedFile   = "deleted-people"
	deletedHeader = "# Hashes of the IDs of deleted people. A restore deletes them again, so keep this file with every copy of a backup.\n# Current at "
)

// DeletedID is the ID of a deleted person, as the table deleted_ids in Postgres has it.
type DeletedID struct {
	ProjectID int64
	Hash      [32]byte
}

// DeletedPeople are all deleted IDs, with the time of the latest deletion of each.
type DeletedPeople map[DeletedID]time.Time

// SaveDeleted adds deleted IDs to the list beside the backups. It never removes one: Postgres
// forgets them when they have no use there, but there can be an older backup somewhere else. It
// also writes a list without people, so that a restore can tell that the list is not lost.
func (f *Folder) SaveDeleted(people DeletedPeople, now time.Time) error {
	f.deleted.Lock()
	defer f.deleted.Unlock()
	all, _, err := f.Deleted()
	if err != nil {
		return err // and keep the file, whatever is wrong with it
	}
	for id, at := range people {
		if at.After(all[id]) {
			all[id] = at
		}
	}
	ids := slices.SortedFunc(maps.Keys(all), func(a, b DeletedID) int {
		if c := all[a].Compare(all[b]); c != 0 {
			return c
		}
		return bytes.Compare(a.Hash[:], b.Hash[:])
	})
	var text bytes.Buffer
	text.WriteString(deletedHeader + now.UTC().Format(time.RFC3339Nano) + "\n")
	for _, id := range ids {
		fmt.Fprintf(&text, "%d %x %s\n", id.ProjectID, id.Hash, all[id].UTC().Format(time.RFC3339Nano))
	}
	return writeFile(filepath.Join(f.Path, deletedFile), text.Bytes())
}

// Deleted returns the list beside the backups, and when it was last known to be complete, which is
// the zero time without the file.
func (f *Folder) Deleted() (people DeletedPeople, current time.Time, err error) {
	people = DeletedPeople{}
	data, err := os.ReadFile(filepath.Join(f.Path, deletedFile))
	if errors.Is(err, fs.ErrNotExist) {
		return people, current, nil
	}
	if err != nil {
		return nil, current, err
	}
	header := strings.Split(deletedHeader, "\n")[1]
	lines := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; lines.Scan(); n++ {
		line := lines.Text()
		if at, ok := strings.CutPrefix(line, header); ok {
			if current, err = time.Parse(time.RFC3339Nano, at); err != nil {
				return nil, current, fmt.Errorf("%s, line %d: %w", deletedFile, n, err)
			}
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		var id DeletedID
		var hash, at string
		if _, err := fmt.Sscan(line, &id.ProjectID, &hash, &at); err != nil {
			return nil, current, fmt.Errorf("%s, line %d: %w", deletedFile, n, err)
		}
		if n, err := hex.Decode(id.Hash[:], []byte(hash[:min(len(hash), 64)])); err != nil || n != len(id.Hash) || len(hash) != 64 {
			return nil, current, fmt.Errorf("%s has a wrong hash: %q", deletedFile, hash)
		}
		if people[id], err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, current, fmt.Errorf("%s, line %d: %w", deletedFile, n, err)
		}
	}
	return people, current, lines.Err()
}
