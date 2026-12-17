package main

// Metadata-only folders (v0.5.0).
//
// The folder tree lives ONLY in the metadata store. A file's folder
// is one field (folder_id) and its storage key is flat (the file id),
// so renaming or moving a folder is a metadata write and never
// touches stored bytes. Backends keep no trace of folders: no
// placeholder objects, no directories on disk.
//
// This file holds the logic shared by every caller — the HTTP
// handlers, the one-time migration, and (later) the S3/WebDAV
// protocol adapters, which will use the same path helpers to present
// the virtual tree as S3 keys / WebDAV collections:
//
//   - resolveFolderPath / ensureFolderPath: path string <-> folder id
//   - folderPath: breadcrumb (root -> folder), used by listings
//   - virtualPath: a file's full virtual path ("照片/2026/a.jpg")
//   - isDescendantOf: the cycle check for folder moves
//   - deleteFolderTree: recursive folder delete
//   - migrateFolders: the one-time legacy-name migration on open
//
// Concurrency: folder rows are changed through the store's
// conditional writes (RenameFolder / MoveFolder guard on the row's
// current state; see store.go), the same applied-flag pattern as
// CompleteFile / ClaimForPurge. The helpers here do the read-then-
// check-then-write sequence; a concurrent change between the read
// and the guarded write loses with ErrWrongState / ErrConflict and
// the handler reports 409 — the tree can never silently end up in
// two places at once.

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// sortFoldersByName orders folders by name (SQL ListFolders orders
// by name too; Redis sorts in Go so both stores agree).
func sortFoldersByName(folders []Folder) {
	sort.Slice(folders, func(i, j int) bool { return folders[i].Name < folders[j].Name })
}

// sortFoldersByParentName orders by (parent_id, name), matching the
// SQL ListAllFolders order.
func sortFoldersByParentName(folders []Folder) {
	sort.Slice(folders, func(i, j int) bool {
		if folders[i].ParentID != folders[j].ParentID {
			return folders[i].ParentID < folders[j].ParentID
		}
		return folders[i].Name < folders[j].Name
	})
}

// validateFolderName rejects names that cannot be one folder
// segment: empty, containing "/", ".." or ".", or NUL. Spaces and
// Unicode are fine; leading/trailing spaces are trimmed by the
// caller (handlers pass the trimmed name).
func validateFolderName(name string) error {
	if name == "" {
		return errors.New("folder name required")
	}
	if strings.ContainsRune(name, 0) {
		return errors.New("folder name contains NUL")
	}
	if strings.Contains(name, "/") {
		return errors.New("folder name must not contain /")
	}
	if name == ".." || name == "." {
		return errors.New("folder name must not be . or ..")
	}
	return nil
}

// validateBasename is validateFolderName for file names: a file's
// stored name is its basename only, so it must be one segment too.
func validateBasename(name string) error {
	if name == "" {
		return errors.New("file name required")
	}
	return validateFolderName(name)
}

// splitLegacyName splits a pre-v0.5 name ("照片/2026/a.jpg") into its
// folder path segments and basename. A name without "/" has no folder
// segments. The segments are validated the same way validateName
// validated the whole name (no "..", no empty segments).
func splitLegacyName(name string) (segments []string, basename string, err error) {
	if err := validateName(name); err != nil {
		return nil, "", err
	}
	parts := strings.Split(name, "/")
	return parts[:len(parts)-1], parts[len(parts)-1], nil
}

// folderPath returns the breadcrumb from the root to folderID:
// [{id:"", name:"根目录"}, {id, name}, ...]. folderID "" returns
// just the root. A missing folder in the chain returns ErrNotFound
// (the tree is corrupt — reconcile reports it via the dangling
// check; listings never call this on a dangling id).
func folderPath(s Store, folderID string) ([]Folder, error) {
	out := []Folder{{ID: "", Name: "根目录"}}
	if folderID == "" {
		return out, nil
	}
	// Walk up to the root, then reverse: at most a few dozen hops
	// for a human-built tree; cap it so a corrupt cycle cannot loop
	// forever (a cycle can only exist if two concurrent moves
	// interleaved past the guarded writes — see MoveFolder).
	var chain []Folder
	cur := folderID
	for hops := 0; hops < 100; hops++ {
		f, err := s.GetFolder(cur)
		if err != nil {
			return nil, err
		}
		chain = append([]Folder{*f}, chain...)
		if f.ParentID == "" {
			return append(out, chain...), nil
		}
		cur = f.ParentID
	}
	return nil, fmt.Errorf("folder chain too deep (possible cycle at %s)", folderID)
}

// virtualPath returns a file's full virtual path: the ancestor
// folder names joined with "/" plus the file's basename. Root files
// return just the basename. This is the path the S3/WebDAV adapters
// will present; the storage key stays the flat file id.
func virtualPath(s Store, f FileRow) (string, error) {
	if f.FolderID == "" {
		return f.Name, nil
	}
	chain, err := folderPath(s, f.FolderID)
	if err != nil {
		return "", err
	}
	parts := make([]string, 0, len(chain))
	for _, folder := range chain[1:] { // skip the virtual root
		parts = append(parts, folder.Name)
	}
	parts = append(parts, f.Name)
	return strings.Join(parts, "/"), nil
}

// isDescendantOf reports whether folderID is ancestorID itself or
// sits below it in the tree. MoveFolder uses it to reject moving a
// folder into itself or one of its descendants (which would create
// a cycle). It walks up from folderID's parent chain, so it needs
// only GetFolder calls.
func isDescendantOf(s Store, folderID, ancestorID string) (bool, error) {
	cur := folderID
	for hops := 0; hops < 100; hops++ {
		if cur == ancestorID {
			return true, nil
		}
		if cur == "" {
			return false, nil
		}
		f, err := s.GetFolder(cur)
		if err != nil {
			return false, err
		}
		cur = f.ParentID
	}
	return false, fmt.Errorf("folder chain too deep (possible cycle at %s)", folderID)
}

// resolveFolderPath turns a slash path ("照片/2026", "" = root) into
// a folder id without creating anything. A missing segment returns
// ErrNotFound. The ?prefix= compat shim and the future protocol
// adapters use it.
func resolveFolderPath(s Store, path string) (string, error) {
	path = strings.Trim(path, "/")
	if path == "" {
		return "", nil
	}
	parent := ""
	for _, seg := range strings.Split(path, "/") {
		f, err := s.GetFolderByParentAndName(parent, seg)
		if err != nil {
			return "", err
		}
		parent = f.ID
	}
	return parent, nil
}

// ensureFolderPath is resolveFolderPath but creating missing
// segments along the way (used by legacy-name uploads: a client
// uploading "照片/2026/a.jpg" gets the folders created for it).
// Concurrent creators of the same segment race on the unique
// (parent_id, name) constraint; the loser re-reads the winner's row.
func ensureFolderPath(s Store, segments []string) (string, error) {
	parent := ""
	now := time.Now().Unix()
	for _, seg := range segments {
		if err := validateFolderName(seg); err != nil {
			return "", err
		}
		f, err := s.GetFolderByParentAndName(parent, seg)
		if err == nil {
			parent = f.ID
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			return "", err
		}
		nf := &Folder{ID: randomID(), ParentID: parent, Name: seg, CreatedAt: now, UpdatedAt: now}
		if err := s.CreateFolder(nf); err != nil {
			if errors.Is(err, ErrConflict) {
				// Lost the race: another request created it first.
				f, rerr := s.GetFolderByParentAndName(parent, seg)
				if rerr != nil {
					return "", rerr
				}
				parent = f.ID
				continue
			}
			return "", err
		}
		parent = nf.ID
	}
	return parent, nil
}

// subtreeFolderIDs returns id plus every descendant folder id
// (breadth-first over ListFolders). Used by folder delete and by the
// listing's recursive folder stats.
func subtreeFolderIDs(s Store, id string) ([]string, error) {
	out := []string{id}
	for i := 0; i < len(out); i++ {
		kids, err := s.ListFolders(out[i])
		if err != nil {
			return nil, err
		}
		for _, k := range kids {
			out = append(out, k.ID)
		}
	}
	return out, nil
}

// deleteFolderTree deletes one folder: every live file in its
// subtree is soft-deleted to trash first, then the folder rows are
// hard-deleted deepest-first. An empty folder (no files, no
// subfolders anywhere below it) is just hard-deleted. The file
// soft-deletes are what land in trash — folders themselves have no
// trash state, so restoring a file whose folder is gone re-parents
// it to the root (see handleFileByID restore). The operation is a
// sequence of store calls, not one transaction: a crash mid-delete
// leaves a partially deleted tree, and re-running the delete
// finishes it (soft-deleting an already-deleted file is idempotent;
// deleting an already-deleted folder row is a no-op).
func deleteFolderTree(s Store, id string, now int64) (filesTrashed, foldersDeleted int, err error) {
	if _, err := s.GetFolder(id); err != nil {
		return 0, 0, err
	}
	ids, err := subtreeFolderIDs(s, id)
	if err != nil {
		return 0, 0, err
	}
	inTree := map[string]bool{}
	for _, fid := range ids {
		inTree[fid] = true
	}
	all, err := s.ListAllFiles()
	if err != nil {
		return 0, 0, err
	}
	for _, f := range all {
		if !inTree[f.FolderID] || f.Status != "completed" {
			continue
		}
		// Only completed files can be soft-deleted; anything else
		// (initiated/multipart intents, already-deleted rows) is
		// left alone — intents expire on their own, and a later
		// complete of an intent in a deleted folder surfaces as a
		// dangling file in reconcile (and shows at the root).
		if err := s.SoftDelete(f.ID, now); err != nil {
			return filesTrashed, foldersDeleted, err
		}
		filesTrashed++
	}
	// Deepest first (children before parents).
	for i := len(ids) - 1; i >= 0; i-- {
		if err := s.DeleteFolderRow(ids[i]); err != nil {
			if errors.Is(err, ErrNotFound) {
				continue // already gone (concurrent delete)
			}
			return filesTrashed, foldersDeleted, err
		}
		foldersDeleted++
	}
	return filesTrashed, foldersDeleted, nil
}

// migrateFolders is the one-time, idempotent migration from
// name-derived folders to metadata folders. It runs once per store
// open (see main.go): every file whose stored name still contains
// "/" gets its folder path materialised as folder rows, its
// folder_id set and its name cut to the basename. The object key is
// never touched — stored objects are not re-keyed. After a run no
// file name contains "/", so a second run is a no-op; the live
// database's 2 expired test rows (verify/komodo-migration.bin)
// migrate like any other file. Runs single-threaded at startup, so
// it uses the unconditional SetFileFolderAndName write.
func migrateFolders(s Store) (migrated int, err error) {
	all, err := s.ListAllFiles()
	if err != nil {
		return 0, err
	}
	for _, f := range all {
		if !strings.Contains(f.Name, "/") {
			continue
		}
		segments, basename, err := splitLegacyName(f.Name)
		if err != nil {
			// A name that fails validation (e.g. "..") cannot be
			// split into folders; leave the row alone and let
			// reconcile report it — never fail startup over one
			// bad legacy row.
			continue
		}
		folderID, err := ensureFolderPath(s, segments)
		if err != nil {
			return migrated, err
		}
		if err := s.SetFileFolderAndName(f.ID, folderID, basename); err != nil {
			return migrated, err
		}
		migrated++
	}
	return migrated, nil
}
