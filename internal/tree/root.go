package tree

import (
	"fmt"
	"strings"

	"github.com/fatih/color"
	"github.com/gopasspw/gopass/internal/out"
	"github.com/gopasspw/gopass/pkg/debug"
)

const (
	symEmpty  = "    "
	symBranch = "├── "
	symLeaf   = "└── "
	symVert   = "│   "
)

var (
	// ErrNotFound is returned when a node is not found.
	ErrNotFound = fmt.Errorf("not found")
	colMount    = color.New(color.FgCyan, color.Bold).SprintFunc()
	colDir      = color.New(color.FgBlue, color.Bold).SprintFunc()
	colLink     = color.New(color.FgYellow, color.Bold).SprintFunc()
	colTpl      = color.New(color.FgGreen, color.Bold).SprintFunc()
	colShadow   = color.New(color.FgRed, color.Bold).SprintFunc()
	// sep is intentionally NOT platform-agnostic. This is used for the CLI output
	// and should always be a regular slash.
	sep = "/"
)

func printable(s string) string {
	return out.Untrusted(s).String()
}

func paint(fn func(a ...any) string, s string, noColor bool) string {
	if noColor {
		return s
	}

	return fn(s)
}

// Root is the root of a tree. It contains a name and a subtree.
type Root struct {
	Name    string
	Meta    string
	Subtree *Tree
	Prefix  string
}

// New creates a new tree.
func New(name string) *Root {
	return &Root{
		Name:    name,
		Subtree: NewTree(),
	}
}

// AddFile adds a new file to the tree.
func (r *Root) AddFile(path string, _ string) error {
	return r.insert(path, false, false, "", "")
}

// AddLink adds a new symlink to the tree.
func (r *Root) AddLink(path, dest string) error {
	return r.insert(path, false, true, dest, "")
}

// AddMount adds a new mount point to the tree.
func (r *Root) AddMount(path, dest string) error {
	return r.insert(path, false, false, dest, "")
}

// AddMountWithMeta adds a new mount point with extra metadata to the tree.
func (r *Root) AddMountWithMeta(path, dest, meta string) error {
	return r.insert(path, false, false, dest, meta)
}

// AddTemplate adds a template to the tree.
func (r *Root) AddTemplate(path string) error {
	return r.insert(path, true, false, "", "")
}

func (r *Root) insert(path string, template, link bool, nodePath, meta string) error {
	t := r.Subtree

	debug.V(4).Log("adding: %s [tpl: %t, link: %t, path: %q]", path, template, link, nodePath)

	// split the path into its components, iterate over them and create
	// the tree structure. Everything but the last element is a folder.
	p := strings.Split(path, "/")
	for i, e := range p {
		n := &Node{
			Name:    e,
			Subtree: NewTree(),
		}
		// this is the final element (a leaf)
		if i == len(p)-1 && template {
			// a template lives in a folder, it is not a secret.
			n.Template = true
		} else if i == len(p)-1 {
			n.Leaf = true
			n.Subtree = nil
			n.Link = link

			if nodePath != "" {
				n.Mount = true
				n.Path = nodePath
				n.Meta = meta
			}

			if link {
				n.Mount = false
			}
		}

		debug.V(4).Log("[%d] %s -> Node: %+v", i, e, n)

		node := t.Insert(n)
		debug.V(4).Log("node after insert: %+v", node)

		// do we need to extend an existing subtree?
		if i < len(p)-1 && node.Subtree == nil {
			node.Subtree = NewTree()
		}

		// re-root t to the new subtree
		t = node.Subtree
	}

	return nil
}

// Format returns a pretty printed string of all nodes in and below
// this node, e.g. `├── baz`.
func (r *Root) Format(maxDepth int) string {
	return r.format(maxDepth, false)
}

// FormatNoColor returns a pretty printed string of all nodes in and below
// this node without ANSI color codes, regardless of color.NoColor.
func (r *Root) FormatNoColor(maxDepth int) string {
	return r.format(maxDepth, true)
}

func (r *Root) format(maxDepth int, noColor bool) string {
	var sb strings.Builder

	// any mount will be colored and include the on-disk path
	_, _ = sb.WriteString(paint(colDir, printable(r.Name), noColor))
	if r.Meta != "" {
		_, _ = sb.WriteString(" " + printable(r.Meta))
	}

	// finish this folders output
	_, _ = sb.WriteString("\n")

	// let our children format themselves
	for i, node := range r.Subtree.Nodes {
		last := i == len(r.Subtree.Nodes)-1
		_, _ = sb.WriteString(node.format("", last, maxDepth, 1, noColor))
	}

	return sb.String()
}

// List returns a flat list of all files in this tree.
func (r *Root) List(maxDepth int) []string {
	out := make([]string, 0, r.Len())
	for _, t := range r.Subtree.Nodes {
		out = append(out, t.list(r.Prefix, maxDepth, 0, true)...)
	}

	return out
}

// ListFolders returns a flat list of all folders in this tree.
func (r *Root) ListFolders(maxDepth int) []string {
	out := make([]string, 0, r.Len())
	for _, t := range r.Subtree.Nodes {
		out = append(out, t.list(r.Prefix, maxDepth, 0, false)...)
	}

	return out
}

// String returns the name of this tree.
func (r *Root) String() string {
	return r.Name
}

// FindFolder returns the subtree rooted at path.
func (r *Root) FindFolder(path string) (*Root, error) {
	path = strings.TrimSuffix(path, "/")
	t := r.Subtree
	p := strings.Split(path, "/")

	for _, e := range p {
		_, node := t.findPositionFor(e)
		if node == nil || node.Subtree == nil {
			return nil, ErrNotFound
		}

		t = node.Subtree
	}

	// path is already separated by sep, do not use the platform separator here.
	return &Root{Name: r.Name, Subtree: t, Prefix: path}, nil
}

// SetName changes the name of this tree.
func (r *Root) SetName(n string) {
	r.Name = n
}

// SetMeta sets optional metadata displayed after the root name.
func (r *Root) SetMeta(m string) {
	r.Meta = m
}

// Len returns the number of entries in this folder and all subfolder including
// this folder itself.
func (r *Root) Len() int {
	var l int
	for _, t := range r.Subtree.Nodes {
		l += t.Len()
	}

	return l
}
