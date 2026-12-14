package backend

import (
	"errors"
	"fmt"
)

// AutoStorage is the record of a store whose files select its backend.
const AutoStorage = "auto"

const (
	fsName      = "fs"
	gitfsName   = "gitfs"
	gogitName   = "gogit"
	jjfsName    = "jjfs"
	fossilName  = "fossilfs"
	cryptfsName = "cryptfs"
)

// ErrMixedCheckout is returned for a fossil checkout that also holds git or
// jj metadata. Fossil checks out such metadata like any other file and git
// and jj do the same with the fossil marker, so the files do not tell which
// program the store was set up with.
var ErrMixedCheckout = errors.New("this fossil checkout also holds git or jj metadata: set storage.backend in the user-level config to select the backend")

// StorageMismatchError reports that the files of a store do not select the
// backend its record or its config names.
type StorageMismatchError struct {
	// Recorded is the backend the store was used with, if the record names it.
	Recorded string
	// Store is storage.backend in the config of the store, if that names it.
	Store string
	// Files is the backend the files of the store select.
	Files string
}

func (e *StorageMismatchError) Error() string {
	if e.Recorded != "" {
		return fmt.Sprintf("the store was used with the %s storage backend, but its files select %s", e.Recorded, e.Files)
	}

	return fmt.Sprintf("the config of the store names the %s storage backend, but its files select %s", e.Store, e.Files)
}

// StorageFiles tells which backends find their files in a store.
type StorageFiles struct {
	CryptFS, Git, JJ, Fossil bool
}

func (f StorageFiles) has(name string) bool {
	switch name {
	case cryptfsName:
		return f.CryptFS
	case gitfsName, gogitName:
		return f.Git
	case jjfsName:
		return f.JJ
	case fossilName:
		return f.Fossil
	}

	return false
}

// selected returns the backend the files select on their own. The order
// matters: git tracks a .jj directory and a mapping file like any other file.
func (f StorageFiles) selected() string {
	for _, name := range []string{cryptfsName, gitfsName, jjfsName, fossilName} {
		if f.has(name) {
			return name
		}
	}

	return fsName
}

// StorageInputs is everything SelectStorage decides on. All backends are
// given by name.
type StorageInputs struct {
	// Requested is the backend requested for this run, e.g. with --storage.
	Requested string
	// Recorded is the backend the store was used with, AutoStorage or empty.
	Recorded string
	// User is storage.backend in the user-level config.
	User string
	// Store is storage.backend as the store sees it: the value in the config
	// of the store, or else User.
	Store string
	Files StorageFiles
}

// StorageChoice is the result of SelectStorage.
type StorageChoice struct {
	// Backend is the backend to open. gitfs stands for both git backends.
	Backend string
	// Record is the value to record for the store, empty to keep the record.
	Record string
}

// SelectStorage returns the backend that opens a store. The rules, first
// match wins:
//
//  1. A requested backend is used. The caller records it once the store is set up.
//  2. A recorded jjfs, fossilfs or cryptfs is used if its files exist, a
//     recorded fs always. Without its files the store is refused.
//  3. A user-level jjfs, fossilfs or cryptfs is used if its files exist, a
//     user-level fs always.
//  4. A fossil checkout with git or jj metadata is refused, unless the
//     user-level config names a git backend and .git exists.
//  5. Without a record, a store config that names jjfs, fossilfs, cryptfs or
//     fs is refused unless the files select that backend.
//  6. The files select the backend.
//
// The config of a store therefore never selects a backend. Which of the git
// backends opens a git store is up to the caller.
//
// A selected jjfs, fossilfs or cryptfs is recorded. Otherwise an existing
// record is kept, and the first use records fs if a config names it and
// AutoStorage if not.
func SelectStorage(in StorageInputs) (StorageChoice, error) {
	if in.Requested != "" {
		return StorageChoice{Backend: in.Requested}, nil
	}

	byFiles := in.Files.selected()
	opens := func(name string) bool {
		return name == fsName || in.Files.has(name)
	}

	if chooses(in.Recorded) {
		if !opens(in.Recorded) {
			return StorageChoice{}, &StorageMismatchError{Recorded: in.Recorded, Files: byFiles}
		}

		return StorageChoice{Backend: in.Recorded, Record: in.Recorded}, nil
	}

	userIsGit := in.User == gitfsName || in.User == gogitName
	use := byFiles

	switch {
	case chooses(in.User) && opens(in.User):
		use = in.User
	case in.Files.Fossil && (in.Files.Git || in.Files.JJ) && (!userIsGit || !in.Files.Git):
		return StorageChoice{}, ErrMixedCheckout
	case in.Recorded == "" && chooses(in.Store) && in.Store != in.User && in.Store != byFiles:
		return StorageChoice{}, &StorageMismatchError{Store: in.Store, Files: byFiles}
	}

	return StorageChoice{Backend: use, Record: in.record(use)}, nil
}

func (in StorageInputs) record(use string) string {
	switch {
	case chooses(use) && use != fsName:
		return use
	case in.Recorded != "":
		return in.Recorded
	case use == fsName && (in.User == fsName || in.Store == fsName):
		return fsName
	}

	return AutoStorage
}

// chooses reports whether name is a backend other than the git backends. The
// files of a store select git unless told otherwise, so only these names make
// a choice.
func chooses(name string) bool {
	switch name {
	case fsName, jjfsName, fossilName, cryptfsName:
		return true
	}

	return false
}
