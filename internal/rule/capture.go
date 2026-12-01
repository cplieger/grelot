package rule

// CaptureHelp is the capture rule as grelot help states it: its first
// paragraph holds design section 3.10's words, which the manual must
// repeat unchanged.
const CaptureHelp = `**Record the owner's ideas as drafts.** When the human owner floats an uncommitted idea, record a draft, quote the relevant words in its body, identify the chat and date, and tell the owner the draft ID.

- An uncommitted idea sounds like "we should probably", "later" or "in a few weeks".
- Record it with ` + "`grelot work draft <path> \"<title>\"`" + `, the body on stdin.
- Answer in one line, such as "noted as draft T88".
- The idea then survives compaction, and the owner can promote it, drop it or leave it.
`
