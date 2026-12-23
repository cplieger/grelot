//go:build !fixture

package product

// servesDelegateLinks is false without the fixture tag: this build mints
// and spends no delegate link (store.ErrLeasesPending), so no delegate
// exists. Identity leases run out in every build.
const servesDelegateLinks = false
