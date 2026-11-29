package main

import (
	"database/sql"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	backupKeep   = 5
	backupPrefix = "stocks-"
	backupSuffix = ".db"
)

// runDailyBackups snapshots the database at startup and then every 24 hours.
func runDailyBackups(db *sql.DB, dir string) {
	for {
		if err := backupDB(db, dir, time.Now()); err != nil {
			log.Printf("backup failed: %v", err)
		}
		time.Sleep(24 * time.Hour)
	}
}

// backupDB writes dir/stocks-YYYYMMDD.db with VACUUM INTO (a consistent copy while
// the server keeps running), skips a day already backed up, and keeps the newest backupKeep.
func backupDB(db *sql.DB, dir string, now time.Time) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	target := filepath.Join(dir, backupPrefix+now.Format("20060102")+backupSuffix)
	if _, err := os.Stat(target); os.IsNotExist(err) {
		tmp := target + ".tmp"
		_ = os.Remove(tmp)
		if _, err := db.Exec(`VACUUM INTO ?`, tmp); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, target); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if n := e.Name(); e.Type().IsRegular() && strings.HasPrefix(n, backupPrefix) && strings.HasSuffix(n, backupSuffix) {
			names = append(names, n)
		}
	}
	// Date-stamped names sort chronologically.
	sort.Strings(names)
	for len(names) > backupKeep {
		if err := os.Remove(filepath.Join(dir, names[0])); err != nil {
			return err
		}
		names = names[1:]
	}
	return nil
}
