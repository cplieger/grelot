package rule

import (
	"net/http"

	"github.com/cplieger/go/errcode"
)

// CodeSpecs answers each refusal code's status and remediation. Every one
// is a 409 answered before any write.
func CodeSpecs() map[errcode.Code]errcode.Spec {
	conflict := func(remediation string) errcode.Spec {
		return errcode.Spec{Status: http.StatusConflict, NoEffect: true, Remediation: remediation}
	}
	return map[errcode.Code]errcode.Spec{
		errcode.Code(CodeDraft):       conflict("Promote the draft with open first; a draft has no owner."),
		errcode.Code(CodeAlreadyOpen): conflict("The task is already open; use take to own it."),
		errcode.Code(CodeTaken):       conflict("Another identity owns the task; ask its owner to give it, or pick another."),
		errcode.Code(CodeNotOwner):    conflict("Only the task's owner can do this; take the task first."),
		errcode.Code(CodeClosed):      conflict("The task is done or dropped; open a new task instead."),
		errcode.Code(CodeTransition):  conflict("The task's state cannot move that way; read it again."),
		errcode.Code(CodeCycle):       conflict("The link would make the task need itself; link another task."),
	}
}
