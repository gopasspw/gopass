package root

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/internal/store/leaf"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/debug"
)

// List will return a flattened list of all tree entries.
func (r *Store) List(ctx context.Context, maxDepth int) ([]string, error) {
	t, err := r.Tree(ctx)
	if err != nil {
		return []string{}, err
	}

	return t.List(maxDepth), nil
}

// Tree returns the tree representation of the entries.
func (r *Store) Tree(ctx context.Context) (*tree.Root, error) {
	root := tree.New("gopass")
	addFileFunc := func(sub *leaf.Store, in ...string) {
		for _, f := range in {
			var ct string

			switch {
			case strings.HasSuffix(f, ".b64"):
				ct = "application/octet-stream"
			case strings.HasSuffix(f, ".yml"):
				ct = "text/yaml"
			case strings.HasSuffix(f, ".yaml"):
				ct = "text/yaml"
			default:
				ct = "text/plain"
			}

			linkTarget, isLink, err := sub.LinkTarget(ctx, f)
			if err != nil {
				out.Errorf(ctx, "Failed to resolve link target for %s: %s", f, err)

				continue
			}

			if isLink {
				err = root.AddLink(f, linkTarget)
			} else {
				err = root.AddFile(f, ct)
			}
			if err != nil {
				out.Errorf(ctx, "Failed to add file %s to tree: %s", f, err)

				continue
			}
		}
	}
	addTplFunc := func(in ...string) {
		for _, f := range in {
			if err := root.AddTemplate(f); err != nil {
				out.Errorf(ctx, "Failed to add template %s to tree: %s", f, err)

				continue
			}
		}
	}

	if r.store == nil {
		return nil, fmt.Errorf("store is not initialized")
	}

	sf, err := r.store.List(ctx, "")
	if err != nil {
		return nil, err
	}

	debug.V(1).Log("[root] adding files: %q", sf)
	addFileFunc(r.store, sf...)
	debug.V(1).Log("[root] Tree: %s", root.Format(-1))
	addTplFunc(r.store.ListTemplates(ctx, "")...)

	mps := r.MountPoints()
	sort.Sort(store.ByPathLen(mps))

	for _, alias := range mps {
		substore := r.mounts[alias]
		if substore == nil {
			continue
		}

		if err := root.AddMount(alias, substore.Path()); err != nil {
			return nil, fmt.Errorf("failed to add mount: %w", err)
		}

		sf, err := substore.List(ctx, "")
		if err != nil {
			return nil, fmt.Errorf("failed to add file: %w", err)
		}

		debug.V(1).Log("[%s] adding files: %q", alias, sf)
		addFileFunc(substore, sf...)
		addTplFunc(substore.ListTemplates(ctx, alias)...)
	}

	return root, nil
}

// HasSubDirs returns true if the named entity has subdirectories.
func (r *Store) HasSubDirs(ctx context.Context, name string) (bool, error) {
	sub, prefix := r.getStore(name)
	if sub == nil {
		return false, fmt.Errorf("store is not initialized")
	}

	entries, err := sub.List(ctx, prefix)
	if err != nil {
		return false, err
	}

	for _, e := range entries {
		if sub.IsDir(ctx, e) {
			return true, nil
		}
	}

	return false, nil
}

// Format will pretty print all entries in this store and all substores.
func (r *Store) Format(ctx context.Context, maxDepth int) (string, error) {
	t, err := r.Tree(ctx)
	if err != nil {
		return "", err
	}

	return t.Format(maxDepth), nil
}
