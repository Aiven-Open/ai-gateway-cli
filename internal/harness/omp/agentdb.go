// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package omp

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"

	"github.com/aiven-open/ai-gateway-cli/internal/fsutil"
)

// AgentDB is OMP's credential store, which `/login` writes and models.yml does not replace.
const AgentDB = ".omp/agent/agent.db"

// StoredKey reports whether OMP's credential store under home may hold an API key saved for the aiven provider. OMP
// sends the models.yml apiKey first, but can retry a refused request with another credential stored for the provider,
// which would replace a sign-in token with that key. A missing store holds none.
//
// The store is SQLite. It is read, never opened as a database or changed, and its write-ahead log is read too, since a
// recent /login may not have reached the main file yet. A row matches when its auth_credentials record has provider
// aiven, credential_type api_key and no disabled_cause. A deleted row whose bytes SQLite has not overwritten yet, or an
// older copy of a page in the log, matches as well, so the answer is "may": it is for a warning, never a refusal.
func StoredKey(home string) (bool, error) {
	for _, name := range []string{AgentDB, AgentDB + "-wal"} {
		data, err := fsutil.ReadFile(filepath.Join(home, filepath.FromSlash(name)))
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return false, err
		}
		if activeAivenKey(data) {
			return true, nil
		}
	}
	return false, nil
}

// aivenRow is the start of an auth_credentials record body for provider aiven with credential_type api_key: SQLite
// stores the two columns after the id, which aliases the rowid and is stored as NULL, back to back.
var aivenRow = []byte("aivenapi_key")

// Serial types of the record header: NULL, and text of the lengths of "aiven" and "api_key".
const (
	nullType     byte = 0
	providerType byte = 13 + 2*5
	credType     byte = 13 + 2*7
)

// activeAivenKey reports whether data holds an auth_credentials record for an aiven api_key whose disabled_cause is
// NULL. The record header precedes the body: its size, then the serial types of id, provider, credential_type, data,
// disabled_cause and any later columns.
func activeAivenKey(data []byte) bool {
	for at := 0; ; {
		i := bytes.Index(data[at:], aivenRow)
		if i < 0 {
			return false
		}
		body := at + i
		at = body + 1
		// A record header holding these columns is a few bytes long, so its size fits one varint byte.
		for start := max(0, body-32); start < body-3; start++ {
			size := body - start
			if int(data[start]) != size || data[start+1] != nullType || data[start+2] != providerType ||
				data[start+3] != credType {
				continue
			}
			types, ok := serialTypes(data[start+4 : body])
			if ok && len(types) >= 2 && types[1] == uint64(nullType) {
				return true
			}
		}
	}
}

// serialTypes decodes b, the rest of a record header, as SQLite varints: big-endian, seven bits a byte, the high bit
// set on every byte but the last, at most nine bytes.
func serialTypes(b []byte) ([]uint64, bool) {
	var types []uint64
	for len(b) > 0 {
		var v uint64
		n, done := 0, false
		for !done && n < len(b) && n < 9 {
			c := b[n]
			n++
			if n == 9 {
				v, done = v<<8|uint64(c), true
			} else {
				v, done = v<<7|uint64(c&0x7f), c&0x80 == 0
			}
		}
		if !done {
			return nil, false
		}
		types = append(types, v)
		b = b[n:]
	}
	return types, true
}
