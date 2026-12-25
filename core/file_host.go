package core

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/compdani/pb-postgress/tools/security"
)

// FileHost is the single file-serving instance shared by all instances using this database.
type FileHost struct {
	Secret       string    `db:"secret" json:"-"`
	InstanceID   string    `db:"instanceId" json:"instanceId"`
	URL          string    `db:"url" json:"url"`
	Mode         string    `db:"mode" json:"mode"`
	RegisteredAt time.Time `db:"registered_at" json:"registered_at,omitempty"`
}

// instanceIDCache keeps the instance id together with the state of
// the db.json file it was read from.
type instanceIDCache struct {
	mu   sync.RWMutex
	id   string
	file os.FileInfo
}

// get returns the cached id if db.json is still the same file.
//
// Note that [SaveDatabaseConfig] always replaces the file.
func (c *instanceIDCache) get(file os.FileInfo) string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if c.id == "" ||
		!os.SameFile(c.file, file) ||
		!c.file.ModTime().Equal(file.ModTime()) ||
		c.file.Size() != file.Size() {
		return ""
	}

	return c.id
}

func (c *instanceIDCache) set(id string, file os.FileInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.id, c.file = id, file
}

// InstanceID returns the id of the current instance stored in db.json,
// generating a new one if missing.
//
// The id is cached until the file changes.
func (app *BaseApp) InstanceID() (string, error) {
	path := filepath.Join(app.DataDir(), "db.json")

	// note: must be before the read so that a change in between is detected by the next call
	file, statErr := os.Stat(path)
	if statErr == nil {
		if id := app.instanceIDCache.get(file); id != "" {
			return id, nil
		}
	}

	data, err := os.ReadFile(path)
	var c DatabaseConfig
	if err == nil {
		if err = json.Unmarshal(data, &c); err != nil {
			return "", err
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if c.InstanceID != "" {
		if statErr == nil {
			app.instanceIDCache.set(c.InstanceID, file)
		}
		return c.InstanceID, nil
	}
	c.Driver, c.DSN = app.config.DBDriver, app.config.DBDSN
	c.InstanceID = security.RandomString(32)
	if err = SaveDatabaseConfig(app.DataDir(), c); err != nil {
		return "", err
	}
	return c.InstanceID, nil
}

// fileStorageCacheTTL bounds how long a file mode or host change made by
// another instance (or directly in the database) can go unnoticed.
const fileStorageCacheTTL = 1 * time.Second

type fileStorageState struct {
	mode string
	host *FileHost // read-only
}

// fileStorageCache keeps the shared file mode and host, because they are
// needed for every file operation. Writers invalidate it after the write is
// committed, and a generation counter keeps a read that overlapped the write
// from being cached afterwards.
type fileStorageCache struct {
	mu       sync.RWMutex
	gen      uint64
	state    *fileStorageState
	loadedAt time.Time
}

func (c *fileStorageCache) get() (*fileStorageState, uint64) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if c.state == nil || time.Since(c.loadedAt) > fileStorageCacheTTL {
		return nil, c.gen
	}

	return c.state, c.gen
}

func (c *fileStorageCache) set(state *fileStorageState, gen uint64, loadedAt time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.gen != gen {
		return // a write happened meanwhile
	}

	c.state, c.loadedAt = state, loadedAt
}

func (c *fileStorageCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.gen++
	c.state = nil
}

// fileStorageState returns the (cached) file mode and host,
// or nil if the related tables don't exist yet.
func (app *BaseApp) fileStorageState() (*fileStorageState, error) {
	// a transaction that changed the state must see its own changes
	if app.txInfo == nil || !app.txInfo.fileStorageChanged.Load() {
		if state, _ := app.fileStorageCache.get(); state != nil {
			return state, nil
		}
	}

	_, gen := app.fileStorageCache.get()
	loadedAt := time.Now()

	// note: the missing state is not cached because hasTable
	// doesn't distinguish it from a failed (e.g. cancelled) query
	if !app.HasTable("_fileHosts") {
		return nil, nil
	}

	mode, err := app.FileMode()
	if err != nil {
		return nil, err
	}

	state := &fileStorageState{mode: mode}

	// the host is not used in s3 mode
	if mode != "s3" {
		state.host, err = app.FileHost()
		if err != nil {
			return nil, err
		}
	}

	// don't share state that may not be committed
	if app.txInfo == nil {
		app.fileStorageCache.set(state, gen, loadedAt)
	}

	return state, nil
}

// onFileStorageChange must be called after changing the file mode or host.
func (app *BaseApp) onFileStorageChange() {
	if app.txInfo == nil {
		app.fileStorageCache.reset()
		return
	}

	app.txInfo.fileStorageChanged.Store(true)
	app.txInfo.OnComplete(func(error) error {
		app.fileStorageCache.reset()
		return nil
	})
}

func (app *BaseApp) FileHost() (*FileHost, error) {
	db := app.DB()
	if db == nil {
		return nil, errors.New("database is not initialized")
	}
	// Load up to two rows so a second registration is an error, not a
	// silent, order-dependent choice.
	var hosts []FileHost
	err := db.Select("id AS instanceId", "url", "mode", "secret", "registered_at").From("_fileHosts").Limit(2).All(&hosts)
	if err != nil {
		return nil, err
	}
	switch len(hosts) {
	case 0:
		return nil, nil
	case 1:
		return &hosts[0], nil
	default:
		return nil, errors.New("more than one file host is registered in _fileHosts; keep one row")
	}
}
func (app *BaseApp) SetFileHost(host FileHost) error {
	u, err := url.Parse(host.URL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("file host requires an absolute http(s) public URL")
	}
	if host.InstanceID == "" || (host.Mode != "full" && host.Mode != "bucket" && host.Mode != "s3") {
		return errors.New("file host requires instanceId and mode full or bucket")
	}
	if host.Secret == "" {
		host.Secret = security.RandomString(64)
	}
	return app.RunInTransaction(func(txApp App) error {
		// Same lock as the bucket's Register, so a concurrent bucket start
		// cannot interleave with this replace.
		if _, err := txApp.DB().NewQuery("LOCK TABLE {{_fileHosts}} IN EXCLUSIVE MODE").Execute(); err != nil {
			return err
		}
		if _, err := txApp.DB().Delete("_fileHosts", nil).Execute(); err != nil {
			return err
		}
		_, err := txApp.DB().Insert("_fileHosts", dbx.Params{"id": host.InstanceID, "url": strings.TrimRight(host.URL, "/"), "mode": host.Mode, "secret": host.Secret, "registered_at": time.Now().UTC()}).Execute()
		if err != nil {
			return err
		}
		asBaseApp(txApp).onFileStorageChange()
		return nil
	})
}
