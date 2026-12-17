package server

import (
	"context"
	"net/http"
	"reflect"
	"slices"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// ProjectRow is a project with its counts. Tag is what If-Match takes.
type ProjectRow struct {
	Name      string          `json:"name"`
	Outcome   string          `json:"outcome"`
	Tag       string          `json:"tag"`
	Paths     []wire.WorkPath `json:"paths"`
	ID        wire.ProjectID  `json:"id"`
	Remaining wire.Count      `json:"remaining"`
	Ready     wire.Count      `json:"ready"`
	Drafts    wire.Count      `json:"drafts"`
	Due       wire.Count      `json:"due"`
}

// ProjectBody is a new project.
type ProjectBody struct {
	Outcome *wire.Text        `json:"outcome,omitempty"`
	Name    wire.Title        `json:"name"`
	Paths   wire.ProjectPaths `json:"paths"`
}

// ProjectUpdateBody carries only the fields to change: an omitted field is
// kept, and one Clear names is cleared. A field is never both sent and
// named in Clear, and one sent as null is refused as invalid_body, so only
// Clear clears one.
type ProjectUpdateBody struct {
	Name    *wire.Title        `json:"name,omitempty"`
	Paths   *wire.ProjectPaths `json:"paths,omitempty"`
	Outcome *wire.Text         `json:"outcome,omitempty"`
	Clear   projectFields      `json:"clear,omitempty"`
}

// ProjectField names a project field an update clears.
type ProjectField string

// ProjectFieldOutcome is the one project field an update clears.
const ProjectFieldOutcome ProjectField = "outcome"

// Values lists every ProjectField, in the order the document does.
func (ProjectField) Values() []string { return []string{string(ProjectFieldOutcome)} }

// projectFields is the fields an update clears.
type projectFields []ProjectField

// Count is the lengths the server takes.
func (projectFields) Count() (lo, hi int) { return 0, 1 }

// ProjectParams names a project.
type ProjectParams struct {
	ID wire.ProjectID `json:"id"`
}

func projectRows() []httpwire.Endpoint {
	owners := []*httpwire.Owner{store.RowOwner}
	row := reflect.TypeFor[ProjectRow]()
	return []httpwire.Endpoint{
		{
			Name: "projects.create", Method: http.MethodPost, Path: "/projects", Summary: "Create a project",
			Description: "Records a project over one path or more, with an optional outcome.",
			Request:     reflect.TypeFor[ProjectBody](), Response: row, Status: http.StatusCreated,
			Access: accessAgentOrOwner, Owners: owners,
		},
		{
			Name: "projects.list", Method: http.MethodGet, Path: "/projects", Summary: "List projects",
			Description: "Lists the projects by id, each with its tag and counts.",
			Query:       reflect.TypeFor[PageQuery](), Response: reflect.TypeFor[httpwire.List[ProjectRow]](),
			List: true, Access: accessAgentOrOwner, Owners: listOwners,
		},
		{
			Name: "projects.update", Method: http.MethodPost, Path: "/projects/{id}/update", Summary: "Change a project",
			Description: "Changes the name, paths or outcome sent, keeping every omitted one and clearing the outcome when clear names it (a member sent as null is refused as invalid_body), if If-Match is the project's tag.",
			Params:      reflect.TypeFor[ProjectParams](), Request: reflect.TypeFor[ProjectUpdateBody](), Response: row,
			IfMatch: true, Access: accessAgentOrOwner, Owners: owners, Codes: []errcode.Code{codeInvalidBody},
		},
	}
}

func (s *Server) projectBindings() []httpwire.Binding {
	return []httpwire.Binding{
		bind("projects.create", s.createProject),
		bind("projects.list", s.projects),
		bind("projects.update", s.updateProject),
	}
}

func (s *Server) createProject(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, ProjectBody, httpwire.None]) (ProjectRow, error) {
	p := &store.Project{Name: string(c.Body.Name), Paths: textsAs[ids.WorkPath](c.Body.Paths)}
	if c.Body.Outcome != nil {
		p.Outcome = string(*c.Body.Outcome)
	}
	got, err := s.stores.Tasks.CreateProject(ctx, p)
	if err != nil {
		return ProjectRow{}, err
	}
	return projectRow(&got), nil
}

func (s *Server) projects(ctx context.Context, c httpwire.Call[httpwire.None, PageQuery, httpwire.None, httpwire.None]) (httpwire.List[ProjectRow], error) {
	p, err := s.stores.Tasks.Projects(ctx, window(ctx, c.Position, c.Backward, c.Limit))
	if err != nil {
		return httpwire.List[ProjectRow]{}, err
	}
	rows := make([]ProjectRow, len(p.Rows))
	for i := range p.Rows {
		rows[i] = projectRow(&p.Rows[i])
	}
	return listOf(c.SealNext, c.SealPrev, rows, &p)
}

func (s *Server) updateProject(ctx context.Context, c httpwire.Call[ProjectParams, httpwire.None, ProjectUpdateBody, httpwire.None]) (ProjectRow, error) {
	u := &store.ProjectUpdate{ClearOutcome: slices.Contains(c.Body.Clear, ProjectFieldOutcome)}
	if u.ClearOutcome && c.Body.Outcome != nil {
		return ProjectRow{}, sentAndCleared()
	}
	if c.Body.Name != nil {
		u.Name = new(string(*c.Body.Name))
	}
	if c.Body.Paths != nil {
		u.Paths = new(textsAs[ids.WorkPath](*c.Body.Paths))
	}
	if c.Body.Outcome != nil {
		u.Outcome = new(string(*c.Body.Outcome))
	}
	got, err := s.stores.Tasks.UpdateProject(ctx, ids.Project(c.Params.ID), c.IfMatch, u)
	if err != nil {
		return ProjectRow{}, err
	}
	return projectRow(&got), nil
}

func projectRow(p *store.Project) ProjectRow {
	return ProjectRow{
		Tag: p.Tag, Name: p.Name, Outcome: p.Outcome, Paths: nonNil(textsAs[wire.WorkPath](p.Paths)), ID: wire.ProjectID(p.ID),
		Remaining: wire.Count(p.Remaining), Ready: wire.Count(p.Ready), Drafts: wire.Count(p.Drafts), Due: wire.Count(p.Due),
	}
}
