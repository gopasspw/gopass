// Package tpl provides functions to handle templates.
// It can parse templates from various formats and generate output for them.
package tpl

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"text/template"

	"github.com/gopasspw/gopass/pkg/gopass"
)

type kvstore interface {
	Get(context.Context, string) (gopass.Secret, error)
}

type payload struct {
	Dir     string
	DirName string
	Path    string
	Name    string
	Content string
}

// Execute executes the given template with full store access (when s is non-nil).
func Execute(ctx context.Context, tpl, name string, content []byte, s kvstore) ([]byte, error) {
	var funcs template.FuncMap
	if s != nil {
		funcs = funcMap(ctx, s)
	} else {
		funcs = PublicFuncMap()
	}

	return execute(tpl, name, content, funcs)
}

// ExecutePublic executes the given template using only the public (non-store-reading)
// template functions. Store-tracked templates (.pass-template, create wizard templates)
// must use this so untrusted repository content cannot read arbitrary secrets.
func ExecutePublic(_ context.Context, tpl, name string, content []byte) ([]byte, error) {
	return execute(tpl, name, content, PublicFuncMap())
}

func execute(tpl, name string, content []byte, funcs template.FuncMap) ([]byte, error) {
	dir := filepath.Dir(name)

	pl := payload{
		Dir:     dir,
		DirName: filepath.Base(dir),
		Path:    name,
		Name:    filepath.Base(name),
		Content: string(content),
	}

	tmpl, err := template.New("tpl").Funcs(funcs).Parse(tpl)
	if err != nil {
		return []byte{}, fmt.Errorf("failed to parse template: %w", err)
	}

	buff := &bytes.Buffer{}
	if err := tmpl.Execute(buff, pl); err != nil {
		return []byte{}, fmt.Errorf("failed to execute template: %w", err)
	}

	return buff.Bytes(), nil
}
