package api

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/gopasspw/gopass/internal/config"
	"github.com/gopasspw/gopass/internal/tree"
	"github.com/gopasspw/gopass/pkg/ctxutil"
	"github.com/schollz/closestmatch"
)

// TreeNode represents a node in the hierarchical password store tree (root,
// mount point, folder, secret leaf, symlink, or template marker).
type TreeNode struct {
	Name       string      `json:"name"`
	Path       string      `json:"path"`
	IsLeaf     bool        `json:"is_leaf,omitempty"`
	IsLink     bool        `json:"is_link,omitempty"`
	LinkTarget string      `json:"link_target,omitempty"`
	IsTemplate bool        `json:"is_template,omitempty"`
	IsMount    bool        `json:"is_mount,omitempty"`
	MountPath  string      `json:"mount_path,omitempty"`
	Children   []*TreeNode `json:"children,omitempty"`
}

// SearchResult describes a single secret entry matching a Search query.
type SearchResult struct {
	Name  string `json:"name"`
	Mount string `json:"mount,omitempty"`
	Score int    `json:"score"`
}

// ListTree returns the full mount-aware hierarchical tree of all entries in the
// password store.
func (g *Gopass) ListTree(ctx context.Context) (*TreeNode, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return nil, ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)

	t, err := g.rs.Tree(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck
	}

	rootNode := &TreeNode{
		Name: t.Name,
		Path: "",
	}
	if t.Subtree != nil {
		rootNode.Children = convertTreeNodes("", t.Subtree.Nodes)
	}

	return rootNode, nil
}

func convertTreeNodes(prefix string, nodes tree.Nodes) []*TreeNode {
	if len(nodes) == 0 {
		return nil
	}

	out := make([]*TreeNode, 0, len(nodes))
	for _, n := range nodes {
		if n == nil {
			continue
		}
		nodePath := n.Name
		if prefix != "" {
			nodePath = prefix + "/" + n.Name
		}

		tn := &TreeNode{
			Name:       n.Name,
			Path:       nodePath,
			IsLeaf:     n.Leaf && !n.Mount,
			IsLink:     n.Link,
			IsTemplate: n.Template,
			IsMount:    n.Mount,
		}
		if n.Link {
			tn.LinkTarget = n.Path
		}
		if n.Mount {
			tn.MountPath = n.Path
		}
		if n.Subtree != nil && len(n.Subtree.Nodes) > 0 {
			tn.Children = convertTreeNodes(nodePath, n.Subtree.Nodes)
		}

		out = append(out, tn)
	}

	return out
}

// Search searches secret names across all loaded mounts without decrypting any
// secret bodies. It performs case-insensitive ranked matching (exact, basename,
// prefix, substring, and multi-token) and falls back to fuzzy matching when
// show.fuzzysearch is enabled.
func (g *Gopass) Search(ctx context.Context, query string) ([]SearchResult, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return nil, ErrNotInitialized
	}

	ctx = g.decorateContext(ctx)

	entries, err := g.rs.List(ctx, tree.INF)
	if err != nil {
		return nil, err //nolint:wrapcheck
	}

	q := strings.TrimSpace(query)
	if q == "" {
		results := make([]SearchResult, 0, len(entries))
		for _, name := range entries {
			results = append(results, SearchResult{
				Name:  name,
				Mount: g.rs.MountPoint(name),
				Score: 0,
			})
		}
		sortSearchResults(results)

		return results, nil
	}

	lowerQ := strings.ToLower(q)
	tokens := strings.Fields(lowerQ)

	var results []SearchResult
	for _, name := range entries {
		if score := scoreSearchMatch(name, lowerQ, tokens); score > 0 {
			results = append(results, SearchResult{
				Name:  name,
				Mount: g.rs.MountPoint(name),
				Score: score,
			})
		}
	}

	if len(results) == 0 && len(entries) > 0 && config.Bool(ctx, "show.fuzzysearch") {
		cm := closestmatch.New(entries, []int{2})
		fuzzyMatches := cm.ClosestN(q, 5)
		seen := make(map[string]struct{}, len(fuzzyMatches))
		for i, match := range fuzzyMatches {
			if match == "" {
				continue
			}
			if _, dup := seen[match]; dup {
				continue
			}
			seen[match] = struct{}{}
			results = append(results, SearchResult{
				Name:  match,
				Mount: g.rs.MountPoint(match),
				Score: max(100-i*10, 1),
			})
		}
	}

	sortSearchResults(results)

	return results, nil
}

func scoreSearchMatch(name, lowerQ string, tokens []string) int {
	lowerName := strings.ToLower(name)
	base := strings.ToLower(path.Base(name))

	switch {
	case lowerName == lowerQ:
		return 1000
	case base == lowerQ:
		return 900
	case strings.HasPrefix(lowerName, lowerQ):
		return 800
	case strings.HasPrefix(base, lowerQ):
		return 750
	case strings.Contains(base, lowerQ):
		return 600
	case strings.Contains(lowerName, lowerQ):
		return 500
	}

	if len(tokens) > 1 {
		for _, tok := range tokens {
			if !strings.Contains(lowerName, tok) {
				return 0
			}
		}

		return 400
	}

	return 0
}

func sortSearchResults(results []SearchResult) {
	slices.SortFunc(results, func(a, b SearchResult) int {
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}

			return 1
		}

		return strings.Compare(a.Name, b.Name)
	})
}

// Copy copies a secret from src to dest. It enforces store.ValidateSecretName,
// unavailable mount checks, core.readonly on the destination mount, and
// recipient-scope boundaries (cross-mount copies that broaden recipients or
// downgrade to plaintext fail closed unless ctxutil.WithForce(ctx, true) is set).
func (g *Gopass) Copy(ctx context.Context, src, dest string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return ErrNotInitialized
	}

	if err := g.rs.ValidateSecretName(src); err != nil {
		return err //nolint:wrapcheck
	}
	if err := g.rs.ValidateSecretName(dest); err != nil {
		return err //nolint:wrapcheck
	}

	ctx = g.decorateContext(ctx)

	destMount := g.rs.MountPoint(dest)
	if config.UserOrStoreBool(config.WithMount(ctx, destMount), "core.readonly") {
		return fmt.Errorf("writing to %s is disabled by `core.readonly`", destMount)
	}

	// Never block on stdin prompts in API callers; cross-mount recipient
	// broadening or plaintext downgrades fail closed unless explicitly forced.
	if !ctxutil.HasInteractive(ctx) {
		ctx = ctxutil.WithInteractive(ctx, false)
	}

	return g.rs.Copy(ctx, src, dest) //nolint:wrapcheck
}

// Link creates a symlink entry at dest pointing to src within the same mount
// and recipient scope. It enforces store.ValidateSecretName, core.readonly,
// and recipient-scope boundaries.
func (g *Gopass) Link(ctx context.Context, src, dest string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.rs == nil {
		return ErrNotInitialized
	}

	if err := g.rs.ValidateSecretName(src); err != nil {
		return err //nolint:wrapcheck
	}
	if err := g.rs.ValidateSecretName(dest); err != nil {
		return err //nolint:wrapcheck
	}

	ctx = g.decorateContext(ctx)

	if !g.rs.SameRecipientScope(ctx, src, dest) {
		return fmt.Errorf("refusing to link %q to %q across different recipient scopes", src, dest)
	}

	return g.rs.Link(ctx, src, dest) //nolint:wrapcheck
}

// RawGet returns the raw decrypted plaintext bytes of a secret without parsing,
// normalizing, or following gopass:// references. Use "" or "latest" for the
// latest revision, or pass an explicit revision identifier.
func (g *Gopass) RawGet(ctx context.Context, name, revision string) ([]byte, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if g.rs == nil {
		return nil, ErrNotInitialized
	}

	if err := g.rs.ValidateSecretName(name); err != nil {
		return nil, err //nolint:wrapcheck
	}

	ctx = g.decorateContext(ctx)

	if revision != "" && revision != "latest" {
		if err := drainQueue(ctx); err != nil {
			return nil, err
		}

		return g.rs.GetRevisionRaw(ctx, name, revision) //nolint:wrapcheck
	}

	return g.rs.GetRaw(ctx, name) //nolint:wrapcheck
}
