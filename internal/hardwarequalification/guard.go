package hardwarequalification

import (
	"bytes"
	"io"
	"os"
	"sync"
	"syscall"
)

type protectedFile struct {
	body []byte
	info os.FileInfo
	// pin keeps the accepted file open. An open inode cannot be freed, so a
	// file removed and recreated while the guard lives gets a different inode
	// number. Without the pin, the freed inode can be reused and the new mtime
	// can equal the old one under coarse timestamp granularity, so a replaced
	// file would match on device, inode, mtime, mode and bytes.
	pin *os.File
}

type Guard struct {
	mu      sync.Mutex
	files   map[string]protectedFile
	invalid bool
}

// readProtected opens and validates filename. On success the returned
// protectedFile holds the open file in pin, and the caller must either keep it
// as the accepted pin of a Guard or close it.
func readProtected(filename string) (protectedFile, error) {
	file, err := os.OpenFile(filename, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return protectedFile{}, ErrAuthorityUnavailable
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0027 != 0 || info.Size() > 2<<20 {
		file.Close()
		return protectedFile{}, ErrAuthorityUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(file, (2<<20)+1))
	after, statErr := file.Stat()
	if err != nil || statErr != nil || len(body) > 2<<20 || info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) || info.Mode() != after.Mode() {
		file.Close()
		return protectedFile{}, ErrAuthorityUnavailable
	}
	return protectedFile{body: body, info: info, pin: file}, nil
}

func NewGuard(paths []string) (*Guard, error) {
	guard := &Guard{files: map[string]protectedFile{}}
	for _, filename := range paths {
		if filename == "" {
			guard.Close()
			return nil, ErrAuthorityUnavailable
		}
		if _, exists := guard.files[filename]; exists {
			continue
		}
		file, err := readProtected(filename)
		if err != nil {
			guard.Close()
			return nil, err
		}
		guard.files[filename] = file
	}
	if err := guard.Check(); err != nil {
		guard.Close()
		return nil, err
	}
	return guard, nil
}

func (guard *Guard) Bytes(filename string) []byte {
	guard.mu.Lock()
	defer guard.mu.Unlock()
	return append([]byte(nil), guard.files[filename].body...)
}

func (guard *Guard) Invalidate() {
	guard.mu.Lock()
	defer guard.mu.Unlock()
	guard.invalid = true
}

// Close releases the pins on the accepted files and latches the guard invalid,
// so a closed guard never reports the protected files as unchanged.
func (guard *Guard) Close() {
	guard.mu.Lock()
	defer guard.mu.Unlock()
	guard.invalid = true
	for filename, accepted := range guard.files {
		if accepted.pin != nil {
			accepted.pin.Close()
			accepted.pin = nil
			guard.files[filename] = accepted
		}
	}
}

func (guard *Guard) Check() error {
	guard.mu.Lock()
	defer guard.mu.Unlock()
	if guard.invalid {
		return ErrAuthorityUnavailable
	}
	for filename, accepted := range guard.files {
		current, err := readProtected(filename)
		changed := err != nil || !os.SameFile(accepted.info, current.info) || accepted.info.Mode() != current.info.Mode() || !accepted.info.ModTime().Equal(current.info.ModTime()) || !bytes.Equal(accepted.body, current.body)
		if current.pin != nil {
			current.pin.Close()
		}
		if changed {
			guard.invalid = true
			return ErrAuthorityUnavailable
		}
	}
	return nil
}
