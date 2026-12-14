package codex

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"sync/atomic"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
)

var ErrFingerprintFileChanged = errors.New("Codex credential version changed")

// FingerprintFileVersion covers the entire file, including extensions that
// cannot be represented exactly in the runtime metadata map.
func FingerprintFileVersion(raw []byte) string {
	return fmt.Sprintf("codex-fp-%x", sha256.Sum256(raw))
}

type fingerprintEditKey struct{}

type fingerprintFileEdit struct {
	path, version string
	fields        []string
	committed     atomic.Bool
}

// WithFingerprintFileEdit confines a versioned panel edit to one file and its
// explicitly edited fields. No credential data is carried through this context.
func WithFingerprintFileEdit(ctx context.Context, path, version string, fields []string) context.Context {
	return context.WithValue(ctx, fingerprintEditKey{}, &fingerprintFileEdit{path: canonicalLockPath(path), version: version, fields: fields})
}

func FingerprintFileEdit(ctx context.Context) *fingerprintFileEdit {
	if ctx == nil {
		return nil
	}
	edit, _ := ctx.Value(fingerprintEditKey{}).(*fingerprintFileEdit)
	return edit
}

// Confirm also detects stores that skip persistence without reporting an error.
func (edit *fingerprintFileEdit) Confirm(err error) error {
	if err == nil && !edit.committed.Load() {
		return errors.New("Codex credential edit was not persisted")
	}
	return err
}

// Save runs at the ordinary store write barrier. Apply the validated values
// to the locked file, never copy unknown numbers back out of the runtime map.
func (edit *fingerprintFileEdit) Save(path string, metadata map[string]any) error {
	if canonicalLockPath(path) != edit.path {
		return ErrFingerprintFileChanged
	}
	return WithFileLock(path, func() error {
		raw, errRead := os.ReadFile(path)
		if errRead != nil || FingerprintFileVersion(raw) != edit.version {
			return ErrFingerprintFileChanged
		}
		doc := ojson.NewDoc(raw)
		fp, _ := metadata[FingerprintMetadataKey].(map[string]any)
		if err := doc.Set(FingerprintMetadataKey+".mode", fp["mode"]); err != nil {
			return err
		}
		for _, field := range edit.fields {
			if value, ok := metadata[field]; ok {
				if err := doc.Set(field, value); err != nil {
					return err
				}
			} else if err := doc.Delete(field); err != nil {
				return err
			}
		}
		if errWrite := writeCredentialBytesAtomic(path, doc.Bytes()); errWrite != nil {
			return errWrite
		}
		edit.committed.Store(true)
		return nil
	})
}

// FingerprintSaveValues is a serialization-only view for existing credential
// saves. The watcher decodes numbers into float64. Preserve unchanged compound
// values from disk without ever publishing RawMessage in a live Auth.
func FingerprintSaveValues(raw []byte, disk, updated map[string]any) map[string]any {
	if _, configured := disk[FingerprintMetadataKey]; !configured || updated == nil {
		return updated
	}
	return exactFingerprintFields(ojson.GetBytesNoCopy(raw, "@this"), disk, updated, true)
}

func exactFingerprintFields(source ojson.Result, disk, updated map[string]any, root bool) map[string]any {
	var out map[string]any
	source.ForEach(func(key, value ojson.Result) bool {
		if value.Type != ojson.Number && value.Type != ojson.JSON {
			return true
		}
		name := key.Str
		current, present := updated[name]
		if !present {
			return true
		}
		var saved any
		switch {
		case reflect.DeepEqual(disk[name], current):
			saved = json.RawMessage(value.Raw)
		case root && (name == "siwc" || name == FingerprintMetadataKey) && value.IsObject():
			// A grant refresh or an explicit edit can change this object.
			// Only consult its direct siblings, never merge arbitrary subtrees.
			before, ok := disk[name].(map[string]any)
			after, valid := current.(map[string]any)
			if !ok || !valid {
				return true
			}
			saved = exactFingerprintFields(value, before, after, false)
		default:
			return true
		}
		if out == nil {
			out = maps.Clone(updated)
		}
		out[name] = saved
		return true
	})
	if out == nil {
		return updated
	}
	return out
}
