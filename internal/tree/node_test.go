package tree

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNodeEquals(t *testing.T) {
	n1 := Node{Name: "node1", Leaf: true}
	n2 := Node{Name: "node1", Leaf: true}
	n3 := Node{Name: "node2", Leaf: false}

	assert.True(t, n1.Equals(n2))
	assert.False(t, n1.Equals(n3))
}

func TestNodeMerge(t *testing.T) {
	n1 := Node{Name: "node1", Leaf: true, Template: true}
	n2 := Node{Name: "node1", Leaf: false, Template: false, Mount: true, Path: "/mnt"}

	merged := n1.Merge(n2)

	assert.Equal(t, "node1", merged.Name)
	assert.False(t, merged.Leaf)
	assert.False(t, merged.Template)
	assert.True(t, merged.Mount)
	assert.Equal(t, "/mnt", merged.Path)
}

func TestNodeMergeLink(t *testing.T) {
	n1 := Node{Name: "node1", Leaf: true}
	n2 := Node{Name: "node1", Leaf: true, Link: true, Path: "other/node1"}

	merged := n1.Merge(n2)

	assert.True(t, merged.Leaf)
	assert.True(t, merged.Link)
	assert.Equal(t, "other/node1", merged.Path)
}

func TestNodeFormat(t *testing.T) {
	n := Node{Name: "node1", Leaf: true}
	expected := "└── node1\n"
	result := n.format("", true, INF, 0, false)

	assert.Equal(t, expected, result)
}

func TestNodeFormatLink(t *testing.T) {
	n := Node{Name: "node1", Leaf: true, Link: true, Path: "other/node1"}
	assert.Equal(t, "└── node1 -> other/node1\n", n.format("", true, INF, 0, false))
}

func TestNodeLen(t *testing.T) {
	n := Node{Name: "node1", Leaf: true}
	assert.Equal(t, 1, n.Len())

	subtree := &Tree{Nodes: []*Node{{Name: "child1", Leaf: true}, {Name: "child2", Leaf: true}}}
	n.Subtree = subtree
	assert.Equal(t, 3, n.Len())
}

func TestNodeList(t *testing.T) {
	n := Node{Name: "node1", Leaf: true}
	expected := []string{"node1"}
	result := n.list("", INF, 0, true)

	assert.Equal(t, expected, result)

	subtree := &Tree{Nodes: []*Node{{Name: "child1", Leaf: true}, {Name: "child2", Leaf: true}}}
	n.Subtree = subtree
	expected = []string{"node1", "node1/child1", "node1/child2"}
	result = n.list("", INF, 0, true)

	assert.Equal(t, expected, result)
}

func TestNodeFormatUntrustedNames(t *testing.T) {
	for _, tc := range []struct {
		name string
		node Node
		want string
	}{
		{"leaf", Node{Name: "a\x1b[1A\rb", Leaf: true}, "└── a[1Ab\n"},
		{"folder with a verb", Node{Name: "50%s", Subtree: NewTree()}, "└── 50%s/\n"},
		{"link", Node{Name: "l%d", Leaf: true, Link: true, Path: "x\x1b]0;t\x07%v"}, "└── l%d -> x]0;t%v\n"},
		{"mount", Node{Name: "m%s", Mount: true, Path: "/p\n%s"}, "└── m%s (/p%s)\n"},
		{"bidi", Node{Name: "leaf\u202e%v", Leaf: true}, "└── leaf%v\n"},
	} {
		assert.Equal(t, tc.want, tc.node.format("", true, INF, 0, false), tc.name)
	}

	r := New("go%spass\x1b[2J\u202e")
	assert.Equal(t, "go%spass[2J\n", r.Format(INF))
	assert.Equal(t, "go%spass[2J\n", r.FormatNoColor(INF))
}
