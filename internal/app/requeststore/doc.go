// Package requeststore keeps the exact provider request of each model step
// of a pi turn (technical plan §52.4), where every repository of the
// session opted in: a repository's maintainer or an administrator turns it
// on (refused while NARVI_TRACE_KEY is unset) and off (which deletes the
// repository's stored requests in the same transaction), each turn decides
// at its dispatch whether it stores (recorded only when it does), and its
// steps' requests arrive as segments a turn holds once each, encrypted
// with AES-256-GCM under a key derived from the trace key, within a 64 MiB
// bound per turn. A step's layout is held even while a segment it cites is
// missing, and the read says whether the request is whole. It is read back byte for byte, checked
// against every digest, for 14 days after its turn ended; a sweep then
// deletes it, and the manifest stays.
package requeststore
