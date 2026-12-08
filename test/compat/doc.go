// Package compat checks that the working tree and a released AirPipe still
// talk to each other. The transfers run when two environment variables name
// the released binaries:
//
//	AIRPIPE_COMPAT_CLI=/path/to/airpipe-v5.1.0 \
//	AIRPIPE_COMPAT_RELAY=/path/to/relay-v5.1.0 \
//	go test ./test/compat -v
//
// The protocol version guard runs always.
package compat
