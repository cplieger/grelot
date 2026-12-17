//go:build !fixture

package product

// servesLeases is false until bolttable v2/expiry ends a delegate at its
// link's deadline. The store reads that deadline, but nothing would end
// the delegate, so a grant and a link's spend answer
// store.ErrLeasesPending instead.
const servesLeases = false
