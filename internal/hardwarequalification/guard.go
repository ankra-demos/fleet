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
}

type Guard struct {
	mu      sync.Mutex
	files   map[string]protectedFile
	invalid bool
}

func readProtected(filename string) (protectedFile, error) {
	file, err := os.OpenFile(filename, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return protectedFile{}, ErrAuthorityUnavailable
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0027 != 0 || info.Size() > 2<<20 {
		return protectedFile{}, ErrAuthorityUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(file, (2<<20)+1))
	after, statErr := file.Stat()
	if err != nil || statErr != nil || len(body) > 2<<20 || info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) || info.Mode() != after.Mode() {
		return protectedFile{}, ErrAuthorityUnavailable
	}
	return protectedFile{body: body, info: info}, nil
}

func NewGuard(paths []string) (*Guard, error) {
	guard := &Guard{files: map[string]protectedFile{}}
	for _, filename := range paths {
		if filename == "" {
			return nil, ErrAuthorityUnavailable
		}
		if _, exists := guard.files[filename]; exists {
			continue
		}
		file, err := readProtected(filename)
		if err != nil {
			return nil, err
		}
		guard.files[filename] = file
	}
	if err := guard.Check(); err != nil {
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

func (guard *Guard) Check() error {
	guard.mu.Lock()
	defer guard.mu.Unlock()
	if guard.invalid {
		return ErrAuthorityUnavailable
	}
	for filename, accepted := range guard.files {
		current, err := readProtected(filename)
		if err != nil || !os.SameFile(accepted.info, current.info) || accepted.info.Mode() != current.info.Mode() || !accepted.info.ModTime().Equal(current.info.ModTime()) || !bytes.Equal(accepted.body, current.body) {
			guard.invalid = true
			return ErrAuthorityUnavailable
		}
	}
	return nil
}
