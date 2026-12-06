package workspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/tapirtests/assistant/internal/generation"
)

const (
	projectName = "tapir.json"
	rulesName   = "tapir.rules.json"
	lockName    = ".tapir-assistant.lock"
	journalName = ".tapir-assistant-journal.json"

	maxWorkspaceFileSize = 16 << 20
	// Journal stores up to four files as base64, plus transaction metadata.
	maxJournalFileSize = 4*((maxWorkspaceFileSize+2)/3)*4 + 1024
)

var ErrConflict = errors.New("workspace revision conflict")

type Store struct {
	dir       string
	afterFile func(string) error
}

type transaction struct {
	Base      generation.Pair
	Candidate generation.Pair
	Started   [2]bool
	Aborted   bool
}

func New(dir string) (*Store, error) {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("workspace path %q is not a directory", absolute)
	}
	return &Store{dir: absolute}, nil
}

// Swagger reads the optional project-local source for a missing operation.
func (s *Store) Swagger(project []byte) ([]byte, error) {
	return generation.ReadSwagger(s.dir, project)
}

// Revision distinguishes a missing file from an empty file.
func Revision(pair generation.Pair) string {
	hash := sha256.New()
	for _, contents := range [][]byte{pair.Project, pair.Rules} {
		if contents == nil {
			hash.Write([]byte{0})
			continue
		}
		hash.Write([]byte{1})
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(contents)))
		hash.Write(length[:])
		hash.Write(contents)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func (s *Store) Read() (generation.Pair, error) {
	var pair generation.Pair
	err := s.withLock(func() error {
		if err := s.recover(); err != nil {
			return err
		}
		var err error
		pair, err = s.readPair()
		return err
	})
	return pair, err
}

func (s *Store) Apply(base, candidate generation.Pair) error {
	if base.Project == nil || candidate.Project == nil {
		return errors.New("both revisions must contain tapir.json")
	}
	if err := checkPairSize(base); err != nil {
		return err
	}
	if err := checkPairSize(candidate); err != nil {
		return err
	}
	return s.withLock(func() error {
		if err := s.recover(); err != nil {
			return err
		}
		current, err := s.readPair()
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %s is missing", ErrConflict, projectName)
		}
		if err != nil {
			return err
		}
		switch Revision(current) {
		case Revision(candidate):
			return nil
		case Revision(base):
		default:
			return ErrConflict
		}

		pending := transaction{Base: base, Candidate: candidate}
		if err := s.writeJournal(&pending); err != nil {
			return err
		}
		err = s.finish(&pending)
		if errors.Is(err, ErrConflict) {
			return errors.Join(err, s.abort(&pending))
		}
		return err
	})
}

func (s *Store) withLock(action func() error) error {
	fd, err := syscall.Open(filepath.Join(s.dir, lockName), syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return fmt.Errorf("open workspace lock: %w", err)
	}
	file := os.NewFile(uintptr(fd), lockName)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("workspace lock is not a regular file")
	}
	for {
		err = syscall.Flock(fd, syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("lock workspace: %w", err)
	}
	return action()
}

func (s *Store) readPair() (generation.Pair, error) {
	project, _, err := s.readFile(projectName)
	if err != nil {
		return generation.Pair{}, err
	}
	if project == nil {
		return generation.Pair{}, &os.PathError{Op: "read", Path: filepath.Join(s.dir, projectName), Err: os.ErrNotExist}
	}
	rules, _, err := s.readFile(rulesName)
	if err != nil {
		return generation.Pair{}, err
	}
	return generation.Pair{Project: project, Rules: rules}, nil
}

func (s *Store) readFile(name string) ([]byte, os.FileMode, error) {
	path := filepath.Join(s.dir, name)
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0644, nil
	}
	if err != nil {
		return nil, 0, &os.PathError{Op: "open", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s is not a regular file", name)
	}
	limit := int64(maxWorkspaceFileSize)
	if name == journalName {
		limit = maxJournalFileSize
	}
	if info.Size() > limit {
		return nil, 0, fmt.Errorf("%s exceeds the %d-byte limit", name, limit)
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, 0, err
	}
	if int64(len(data)) > limit {
		return nil, 0, fmt.Errorf("%s exceeds the %d-byte limit", name, limit)
	}
	return data, info.Mode().Perm(), nil
}

func checkPairSize(pair generation.Pair) error {
	if len(pair.Project) > maxWorkspaceFileSize {
		return fmt.Errorf("%s exceeds the %d-byte limit", projectName, maxWorkspaceFileSize)
	}
	if len(pair.Rules) > maxWorkspaceFileSize {
		return fmt.Errorf("%s exceeds the %d-byte limit", rulesName, maxWorkspaceFileSize)
	}
	return nil
}

func (s *Store) recover() error {
	data, _, err := s.readFile(journalName)
	if err != nil || data == nil {
		return err
	}
	var pending transaction
	if err := json.Unmarshal(data, &pending); err != nil {
		return fmt.Errorf("read workspace journal: %w", err)
	}
	if pending.Base.Project == nil || pending.Candidate.Project == nil {
		return errors.New("workspace journal is missing a project version")
	}
	if err := checkPairSize(pending.Base); err != nil {
		return err
	}
	if err := checkPairSize(pending.Candidate); err != nil {
		return err
	}
	if pending.Aborted {
		return s.rollback(&pending)
	}
	err = s.finish(&pending)
	if errors.Is(err, ErrConflict) {
		return s.abort(&pending)
	}
	return err
}

func (s *Store) writeJournal(pending *transaction) error {
	data, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	if err := s.replace(journalName, data, 0600); err != nil {
		return fmt.Errorf("write workspace journal: %w", err)
	}
	return nil
}

func (s *Store) abort(pending *transaction) error {
	pending.Aborted = true
	if err := s.writeJournal(pending); err != nil {
		return err
	}
	return s.rollback(pending)
}

type fileChange struct {
	name      string
	base      []byte
	candidate []byte
}

func (pending *transaction) files() [2]fileChange {
	return [2]fileChange{
		{projectName, pending.Base.Project, pending.Candidate.Project},
		{rulesName, pending.Base.Rules, pending.Candidate.Rules},
	}
}

func (s *Store) rollback(pending *transaction) error {
	for index, file := range pending.files() {
		if !pending.Started[index] {
			continue
		}
		current, mode, err := s.readFile(file.name)
		if err != nil {
			return err
		}
		if sameFile(current, file.candidate) {
			if err := s.replace(file.name, file.base, mode); err != nil {
				return fmt.Errorf("restore %s: %w", file.name, err)
			}
		}
	}
	return s.replace(journalName, nil, 0)
}

func (s *Store) finish(pending *transaction) error {
	files := pending.files()
	// Check both files before changing either. An editor may have written to
	// one of them since this transaction was interrupted.
	for _, file := range files {
		if _, _, err := s.checkFile(file.name, file.base, file.candidate); err != nil {
			return err
		}
	}
	for index, file := range files {
		current, mode, err := s.checkFile(file.name, file.base, file.candidate)
		if err != nil {
			return err
		}
		if sameFile(current, file.candidate) {
			continue
		}
		if !pending.Started[index] {
			pending.Started[index] = true
			if err := s.writeJournal(pending); err != nil {
				return err
			}
			current, mode, err = s.checkFile(file.name, file.base, file.candidate)
			if err != nil {
				return err
			}
			if sameFile(current, file.candidate) {
				pending.Started[index] = false
				if err := s.writeJournal(pending); err != nil {
					return err
				}
				continue
			}
		}
		if err := s.replace(file.name, file.candidate, mode); err != nil {
			return fmt.Errorf("apply %s: %w", file.name, err)
		}
		if s.afterFile != nil {
			if err := s.afterFile(file.name); err != nil {
				return err
			}
		}
	}
	for _, file := range files {
		if _, _, err := s.checkFile(file.name, file.candidate, file.candidate); err != nil {
			return err
		}
	}
	return s.replace(journalName, nil, 0)
}

func (s *Store) checkFile(name string, base, candidate []byte) ([]byte, os.FileMode, error) {
	current, mode, err := s.readFile(name)
	if err != nil {
		return nil, 0, err
	}
	if !sameFile(current, base) && !sameFile(current, candidate) {
		return nil, 0, fmt.Errorf("%w: %s changed", ErrConflict, name)
	}
	return current, mode, nil
}

func sameFile(left, right []byte) bool {
	return (left == nil) == (right == nil) && bytes.Equal(left, right)
}

func (s *Store) replace(name string, contents []byte, mode os.FileMode) error {
	target := filepath.Join(s.dir, name)
	if contents == nil {
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return s.syncDirectory()
	}
	file, err := os.CreateTemp(s.dir, ".tapir-assistant-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.Write(contents); err != nil {
		return err
	}
	if err := file.Chmod(mode); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), target); err != nil {
		return err
	}
	return s.syncDirectory()
}

func (s *Store) syncDirectory() error {
	dir, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
