// How a password is kept and compared: as a slow hash with a salt, with a limit on wrong tries, and with a memory of
// the ones that were right, because an agent that sends its password with every call should not wait for the slow hash.

package service

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	hashKind   = "pbkdf2-sha256"
	hashRounds = 600_000
	hashSize   = 32
	saltSize   = 16
)

const (
	// maxWrong is how many wrong passwords a username may be given within tryFor before it has to wait.
	maxWrong = 20
	tryFor   = time.Minute
	// maxKept bounds what a desk remembers.
	maxKept = 10_000
	// maxHashing is how many passwords are hashed at the same time.
	maxHashing = 4
	// maxWaiting is how many wait for that. Whoever comes after them is sent away.
	maxWaiting = 50
)

// hashPassword is what is kept of a password: "pbkdf2-sha256$<rounds>$<salt>$<hash>".
func hashPassword(password string) (string, error) {
	salt := make([]byte, saltSize)
	_, _ = rand.Read(salt)
	sum, err := pbkdf2.Key(sha256.New, password, salt, hashRounds, hashSize)
	if err != nil {
		return "", err
	}
	b := base64.RawStdEncoding
	return fmt.Sprintf("%s$%d$%s$%s", hashKind, hashRounds, b.EncodeToString(salt), b.EncodeToString(sum)), nil
}

// fits tells whether a password is the one of a hash.
func fits(hash, password string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != hashKind {
		return false
	}
	rounds, err := strconv.Atoi(parts[1])
	salt, err2 := base64.RawStdEncoding.DecodeString(parts[2])
	want, err3 := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || err2 != nil || err3 != nil || rounds < 1 || len(want) != hashSize {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, rounds, hashSize)
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

// nobodysHash is compared with when nobody has a username, so that the answer takes as long as for somebody.
var nobodysHash = sync.OnceValue(func() string {
	h, _ := hashPassword(rand.Text())
	return h
})

// tries are the passwords given for one username since a moment.
type tries struct {
	n     int
	since time.Time
}

// desk compares passwords. The zero value is ready.
type desk struct {
	once  sync.Once
	key   []byte
	seats chan struct{}
	queue chan struct{}

	mu    sync.Mutex
	tried map[string]tries
	right map[[sha256.Size]byte]bool
}

// open makes what a desk needs the first time.
func (d *desk) open() {
	d.once.Do(func() {
		d.key = make([]byte, sha256.Size)
		_, _ = rand.Read(d.key)
		d.seats, d.queue = make(chan struct{}, maxHashing), make(chan struct{}, maxHashing+maxWaiting)
		d.tried, d.right = map[string]tries{}, map[[sha256.Size]byte]bool{}
	})
}

// mark is what a desk remembers of a right password. It says nothing without the key, which never leaves the process.
func (d *desk) mark(hash, password string) [sha256.Size]byte {
	m := hmac.New(sha256.New, d.key)
	_, _ = m.Write([]byte(hash + "\x00" + password))
	return [sha256.Size]byte(m.Sum(nil))
}

// known tells whether a password was right for a hash before.
func (d *desk) known(mark [sha256.Size]byte) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.right[mark]
}

// try counts a try before it is made, and tells whether the username may have one.
func (d *desk) try(username string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.tried) >= maxKept {
		clear(d.tried)
	}
	t := d.tried[username]
	if now().Sub(t.since) >= tryFor {
		t = tries{since: now()}
	}
	t.n++
	d.tried[username] = t
	return t.n <= maxWrong
}

// was remembers a right password, and forgets the wrong ones before it.
func (d *desk) was(username string, mark [sha256.Size]byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.right) >= maxKept {
		clear(d.right)
	}
	d.right[mark] = true
	delete(d.tried, username)
}

// seat waits for a turn to hash, until the caller leaves. It gives back what ends the turn.
func (d *desk) seat(ctx context.Context) (func(), error) {
	select {
	case d.queue <- struct{}{}:
	default:
		return nil, errBusy
	}
	select {
	case d.seats <- struct{}{}:
		return func() { <-d.seats; <-d.queue }, nil
	case <-ctx.Done():
		<-d.queue
		return nil, errBusy
	}
}

// compare tells whether a password is the one of a hash. It fails when the username had too many tries, or when too
// many wait.
func (d *desk) compare(ctx context.Context, username, hash, password string) (bool, error) {
	d.open()
	mark := d.mark(hash, password)
	if d.known(mark) {
		return true, nil
	}
	if !d.try(username) {
		return false, errTries
	}
	leave, err := d.seat(ctx)
	if err != nil {
		return false, err
	}
	defer leave()
	if !fits(hash, password) {
		return false, nil
	}
	d.was(username, mark)
	return true, nil
}
