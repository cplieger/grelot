//go:build linux

package server

import (
	"context"
	"net/http"
	"slices"

	"github.com/cplieger/access"
	"github.com/cplieger/access/accesswire"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// personRows are the calls that a person can make and no agent.
func personRows() []row {
	return []row{
		answers(row{
			person: true, Name: "items.keep", Method: http.MethodPost, Path: pathItems + "/{id}/keep", Summary: "Keep what nobody looks after",
			Description: "Only the user. Nobody asks any more whether this unfinished work or idea shall stay, though nobody has it or anything in it. It is asked again once somebody had something of it and it was free again. For an item that lies in another one it counts for the outermost. Sent twice it changes nothing more.",
			Codes:       []errcode.Code{store.NoItem},
		}, (*Server).keepItem),
		answers(row{
			person: true, Name: "items.delete", Method: http.MethodDelete, Path: pathItems + "/{id}", Summary: "Delete an item for good",
			Description: explained("Only the user. The item is gone at once with all that lies in it, whoever wrote it, also what is left of something that has ended. Work elsewhere that needs unfinished work in it finds that dropped, and a question in it closed. Its words leave the file of the store the next night, and stay in the backups that were made before.",
				"`deleted`: how many items that were.",
			),
			Codes: []errcode.Code{store.NoItem},
		}, (*Server).deleteItem),
		answers(row{
			person: true, Name: "agents.move", Method: http.MethodPost, Path: "/agents/move", Summary: "Give a name to another machine",
			Description: explained("Only the user. A name belongs to the key of the machine it came with. This gives it to another key, with its work, its documents and all that waits for it, as when a machine got a new key. The next session there that registers under the name is its agent. The session that was it before has to register anew. Sent twice it changes nothing more.",
				"`name`: whose name it is.",
				"`key`: the number of the key, as auth.apikeys lists it.",
			),
			Codes: []errcode.Code{httpwire.CodeInvalidBody, store.NoAgent},
		}, (*Server).moveAgent),
	}
}

func (s *Server) keepItem(ctx context.Context, _ *caller, c call[wire.ItemRef, none, none]) (wire.Said, error) {
	return wire.Said{}, s.store.Keep(ctx, int64(c.Params.ID))
}

func (s *Server) deleteItem(ctx context.Context, _ *caller, c call[wire.ItemRef, none, none]) (wire.Deleted, error) {
	n, err := s.store.Delete(ctx, int64(c.Params.ID))
	return wire.Deleted{Deleted: wire.Count(n)}, err
}

func (s *Server) moveAgent(ctx context.Context, _ *caller, c call[none, none, wire.MoveAgent]) (wire.Said, error) {
	on, err := s.machineOf(ctx, c.Body.Key)
	if err != nil {
		return wire.Said{}, err
	}
	a, err := s.store.MoveAgent(ctx, string(c.Body.Name), on.id)
	if err == nil {
		s.sessions.news(a.ID) // whoever waits for it has it no longer
		s.tools.look()
		s.log.InfoContext(ctx, "agents.agent.moved", "agent", a.Name, "machine", on.name)
	}
	return wire.Said{}, err
}

// machineOf is the machine with a key of the person who calls.
func (s *Server) machineOf(ctx context.Context, key wire.Number) (on machine, err error) {
	p, _ := accesswire.Principal(ctx)
	keys, err := s.people.APIKeys(ctx, p)
	if err != nil {
		return on, err
	}
	i := slices.IndexFunc(keys, func(k access.Key) bool { return k.ID == int64(key) })
	if i < 0 {
		return on, wrongField("key", errcode.FieldUnknown)
	}
	on.name = keys[i].Label
	on.id, err = s.machine(ctx, keys[i].ID, on.name)
	return on, err
}
