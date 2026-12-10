package server

import (
	"context"
	"net/http"
	"reflect"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// ProjectRow is a project with its counts. Tag is what If-Match takes.
type ProjectRow struct {
	Name      string          `json:"name"`
	Outcome   string          `json:"outcome"`
	Paths     []wire.WorkPath `json:"paths"`
	Tag       httpwire.Tag    `json:"tag"`
	ID        wire.ProjectID  `json:"id"`
	Remaining int64           `json:"remaining"`
	Ready     int64           `json:"ready"`
	Drafts    int64           `json:"drafts"`
	Due       int64           `json:"due"`
}

// ProjectBody is a new project.
type ProjectBody struct {
	Outcome *wire.Text        `json:"outcome,omitempty"`
	Name    wire.Title        `json:"name"`
	Paths   wire.ProjectPaths `json:"paths"`
}

// ProjectUpdateBody carries only the fields to change: an omitted field is
// kept, and Outcome sent as null is cleared.
type ProjectUpdateBody struct {
	Name    *wire.Title               `json:"name,omitempty"`
	Paths   *wire.ProjectPaths        `json:"paths,omitempty"`
	Outcome wire.Clearable[wire.Text] `json:"outcome,omitzero"`
}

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
			List: true, Access: accessAgentOrOwner, Owners: owners,
		},
		{
			Name: "projects.update", Method: http.MethodPost, Path: "/projects/{id}/update", Summary: "Change a project",
			Description: "Changes the name, paths or outcome sent, keeping every omitted one and clearing an outcome sent as null, if If-Match is the project's tag.",
			Params:      reflect.TypeFor[ProjectParams](), Request: reflect.TypeFor[ProjectUpdateBody](), Response: row,
			IfMatch: true, Access: accessAgentOrOwner, Owners: owners,
		},
	}
}

func (s *Server) projectBindings() []httpwire.Binding {
	return []httpwire.Binding{
		httpwire.Bind("projects.create", s.createProject),
		httpwire.Bind("projects.list", s.projects),
		httpwire.Bind("projects.update", s.updateProject),
	}
}

func (s *Server) createProject(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, ProjectBody, httpwire.None]) (ProjectRow, error) {
	p := &store.Project{Name: string(c.Body.Name), Paths: c.Body.Paths}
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
	p, err := s.stores.Tasks.Projects(ctx, window(c.Position, c.Backward, c.Limit))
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
	u := &store.ProjectUpdate{ClearOutcome: c.Body.Outcome.Null}
	if c.Body.Name != nil {
		u.Name = new(string(*c.Body.Name))
	}
	if c.Body.Paths != nil {
		u.Paths = new([]wire.WorkPath(*c.Body.Paths))
	}
	if c.Body.Outcome.Set && !c.Body.Outcome.Null {
		u.Outcome = new(string(c.Body.Outcome.Value))
	}
	got, err := s.stores.Tasks.UpdateProject(ctx, c.Params.ID, c.IfMatch, u)
	if err != nil {
		return ProjectRow{}, err
	}
	return projectRow(&got), nil
}

func projectRow(p *store.Project) ProjectRow {
	return ProjectRow{
		Tag: p.Tag, Name: p.Name, Outcome: p.Outcome, Paths: nonNil(p.Paths), ID: p.ID,
		Remaining: int64(p.Remaining), Ready: int64(p.Ready), Drafts: int64(p.Drafts), Due: int64(p.Due),
	}
}
