//go:build !unix

package transfer

// O_EXCL already refuses an existing name on these systems.
const oNoFollow = 0
