//go:build !fixture

package product

// servesLeases is false without the fixture tag: nothing ends a delegate
// at its link's deadline, so a grant and a link's spend answer
// store.ErrLeasesPending.
const servesLeases = false
