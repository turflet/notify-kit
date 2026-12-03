package app

import (
	"context"
	"errors"
	"fmt"
	htmltmpl "html/template"
	"io"
	"strconv"
	"strings"
	texttmpl "text/template"

	domain "github.com/vishalyadav0987/notifykit/notification"
)

// RenderedTemplate is a template with the request's variables filled in.
// Parts the template does not define are empty.
type RenderedTemplate struct {
	EmailSubject string
	EmailHTML    string
	PushTitle    string
	PushBody     string
}

// TemplateRenderer renders database templates. HTML is escaped with
// html/template; subjects and push texts are plain text.
type TemplateRenderer struct {
	templates domain.TemplateRepository
}

func NewTemplateRenderer(templates domain.TemplateRepository) *TemplateRenderer {
	return &TemplateRenderer{templates: templates}
}

// Render returns ErrInvalidSendRequest for an unknown template or missing
// variables; database errors and broken templates stay internal errors.
func (r *TemplateRenderer) Render(ctx context.Context, name string, vars map[string]any) (*RenderedTemplate, error) {
	t, err := r.templates.GetTemplateByName(ctx, name)
	if errors.Is(err, domain.ErrTemplateNotFound) || errors.Is(err, domain.ErrTemplateInactive) {
		return nil, invalidf("template %q: %v", name, err)
	}
	if err != nil {
		return nil, err
	}

	values := make(map[string]any, len(vars))
	for k, v := range vars {
		if values[k], err = templateValue(v); err != nil {
			return nil, invalidf("template_vars.%s: %v", k, err)
		}
	}

	out := &RenderedTemplate{}
	for _, p := range []struct {
		part, source string
		html         bool
		dst          *string
	}{
		{"email_subject", t.EmailSubject, false, &out.EmailSubject},
		{"email_html", t.EmailHTML, true, &out.EmailHTML},
		{"push_title", t.PushTitle, false, &out.PushTitle},
		{"push_body", t.PushBody, false, &out.PushBody},
	} {
		if *p.dst, err = renderPart(t.Name+"."+p.part, p.source, p.html, values); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func renderPart(name, source string, html bool, values map[string]any) (string, error) {
	var (
		tmpl interface{ Execute(io.Writer, any) error }
		err  error
	)
	if html {
		tmpl, err = htmltmpl.New(name).Option("missingkey=error").Parse(source)
	} else {
		tmpl, err = texttmpl.New(name).Option("missingkey=error").Parse(source)
	}
	if err != nil {
		return "", fmt.Errorf("parse template: %w", err)
	}
	var sb strings.Builder
	if err := tmpl.Execute(&sb, values); err != nil {
		return "", invalidf("cannot render template: %v", err)
	}
	return sb.String(), nil
}

// templateValue prepares a decoded JSON value for rendering. Numbers become
// plain decimals (Go would print 1499000 as 1.499e+06) and null is rejected
// because it would render as "<no value>" despite missingkey=error.
func templateValue(v any) (any, error) {
	var err error
	switch x := v.(type) {
	case nil:
		return nil, errors.New("null is not allowed")
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			if out[k], err = templateValue(e); err != nil {
				return nil, err
			}
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			if out[i], err = templateValue(e); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return v, nil
}
