package root

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/internal/store"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/debug"
)

// templateName returns name as the leaf store resolves it to a file. Without
// it "/mount/tpl" would be routed to the root store and written below the
// mount point. A name that leaves the store keeps its leading "..", so that
// the storage refuses it.
func templateName(name string) string {
	clean := path.Clean(strings.TrimLeft(filepath.ToSlash(name), "/"))
	if clean == "." {
		return ""
	}

	return clean
}

// LookupTemplate will lookup and return a template.
func (r *Store) LookupTemplate(ctx context.Context, name string) (string, []byte, bool) {
	name = templateName(name)
	oName := name
	sub, name := r.getStore(name)
	if sub == nil {
		return "", nil, false
	}
	tName, content, found := sub.LookupTemplate(ctx, name)
	tName = filepath.Join(r.MountPoint(oName), tName)

	return tName, content, found
}

// TemplateTree returns a tree of all templates.
func (r *Store) TemplateTree(ctx context.Context) (*tree.Root, error) {
	if r.store == nil {
		return nil, fmt.Errorf("store is not initialized")
	}

	root := tree.New("gopass")

	for _, t := range r.store.ListTemplates(ctx, "") {
		debug.Log("[<root>] Adding template %s", t)

		if err := root.AddFile(t, "gopass/template"); err != nil {
			out.Errorf(ctx, "Failed to add file to tree: %s", err)
		}
	}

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

		for _, t := range substore.ListTemplates(ctx, alias) {
			debug.Log("[%s] Adding template %s", alias, t)

			if err := root.AddFile(t, "gopass/template"); err != nil {
				out.Errorf(ctx, "Failed to add file to tree: %s", err)
			}
		}
	}

	return root, nil
}

// HasTemplate returns true if the template exists.
func (r *Store) HasTemplate(ctx context.Context, name string) bool {
	sub, name := r.getStore(templateName(name))
	if sub == nil {
		return false
	}

	return sub.HasTemplate(ctx, name)
}

// GetTemplate will return the content of the named template.
func (r *Store) GetTemplate(ctx context.Context, name string) ([]byte, error) {
	sub, name := r.getStore(templateName(name))
	if sub == nil {
		return nil, fmt.Errorf("store is not initialized")
	}

	return sub.GetTemplate(ctx, name)
}

// SetTemplate will (over)write the content to the template file.
func (r *Store) SetTemplate(ctx context.Context, name string, content []byte) error {
	name = templateName(name)
	if err := r.checkMountAvailable(name); err != nil {
		return err
	}

	sub, name := r.getStore(name)
	if sub == nil {
		return fmt.Errorf("store is not initialized")
	}

	return sub.SetTemplate(ctx, name, content)
}

// RemoveTemplate will delete the named template if it exists.
func (r *Store) RemoveTemplate(ctx context.Context, name string) error {
	sub, name := r.getStore(templateName(name))
	if sub == nil {
		return fmt.Errorf("store is not initialized")
	}

	return sub.RemoveTemplate(ctx, name)
}
