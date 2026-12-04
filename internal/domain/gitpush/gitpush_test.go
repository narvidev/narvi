package gitpush

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// The object ids and capability lists below are what git 2.54 wrote
// pushing to a local repository with GIT_TRACE_PACKET on: a first push of
// main, then main and a second branch in one push.
const (
	zeroOID = "0000000000000000000000000000000000000000"
	oidOne  = "c9644cf25912e5ae5a34bb1d1f44c8589321cad3"
	oidTwo  = "4fdf38749c39de9aad4dc1bb9cd9b7aa23a43616"
	gitCaps = " report-status-v2 side-band-64k quiet object-format=sha1 agent=git/2.54.0-Darwin"
	// gitAdvertCaps is the capability list a receive-pack advertised.
	gitAdvertCaps = "report-status report-status-v2 delete-refs side-band-64k quiet atomic ofs-delta object-format=sha1 agent=git/2.54.0-Darwin"
)

// pkts frames each line as one pkt-line; "" is a flush.
func pkts(t testing.TB, lines ...string) []byte {
	t.Helper()
	var out []byte
	for _, l := range lines {
		if l == "" {
			out = AppendFlush(out)
			continue
		}
		var err error
		if out, err = AppendPkt(out, []byte(l)); err != nil {
			t.Fatalf("AppendPkt(%q): %v", l, err)
		}
	}
	return out
}

func TestPktLen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		header   string
		wantLen  int
		wantKind PktKind
		wantErr  error
	}{
		{header: "0000", wantLen: 4, wantKind: PktFlush},
		{header: "0001", wantLen: 4, wantKind: PktDelim},
		{header: "0002", wantLen: 4, wantKind: PktResponseEnd},
		{header: "0005", wantLen: 5, wantKind: PktData},
		{header: "fff0", wantLen: MaxPktLen, wantKind: PktData},
		{header: "FFF0", wantLen: MaxPktLen, wantKind: PktData},
		{header: "0004", wantErr: ErrMalformedPkt},
		{header: "0003", wantErr: ErrMalformedPkt},
		{header: "fff1", wantErr: ErrMalformedPkt},
		{header: "00g1", wantErr: ErrMalformedPkt},
		{header: "000", wantErr: ErrShortPkt},
	} {
		n, kind, err := PktLen([]byte(tc.header))
		if tc.wantErr != nil {
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("PktLen(%q) err = %v, want %v", tc.header, err, tc.wantErr)
			}
			continue
		}
		if err != nil || n != tc.wantLen || kind != tc.wantKind {
			t.Errorf("PktLen(%q) = %d, %v, %v; want %d, %v", tc.header, n, kind, err, tc.wantLen, tc.wantKind)
		}
	}
}

func TestNextPktAndAppendPkt(t *testing.T) {
	t.Parallel()
	buf := pkts(t, "hello\n", "")
	payload, kind, n, err := NextPkt(buf)
	if err != nil || kind != PktData || string(payload) != "hello\n" || n != 10 {
		t.Fatalf("NextPkt = %q, %v, %d, %v", payload, kind, n, err)
	}
	if _, kind, n, err = NextPkt(buf[n:]); err != nil || kind != PktFlush || n != 4 {
		t.Fatalf("second NextPkt = %v, %d, %v; want a flush", kind, n, err)
	}
	if _, _, _, err := NextPkt(buf[:8]); !errors.Is(err, ErrShortPkt) {
		t.Fatalf("NextPkt on a cut pkt-line err = %v, want ErrShortPkt", err)
	}
	if _, err := AppendPkt(nil, nil); err == nil {
		t.Fatal("AppendPkt of an empty payload succeeded")
	}
	if _, err := AppendPkt(nil, make([]byte, MaxPktLen-3)); err == nil {
		t.Fatal("AppendPkt of an oversized payload succeeded")
	}
}

func TestParseReceivePackRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		body    []byte
		want    ReceivePackRequest
		wantErr error
	}{
		{
			name: "git's first push of a branch",
			body: pkts(t, zeroOID+" "+oidOne+" refs/heads/main\x00"+gitCaps, ""),
			want: ReceivePackRequest{
				Commands:     []Command{{Old: zeroOID, New: oidOne, Ref: "refs/heads/main"}},
				Capabilities: strings.Fields(gitCaps),
			},
		},
		{
			name: "two commands, the second without capabilities",
			body: pkts(t, oidOne+" "+oidTwo+" refs/heads/main\x00"+gitCaps, zeroOID+" "+oidTwo+" refs/heads/other", ""),
			want: ReceivePackRequest{
				Commands: []Command{
					{Old: oidOne, New: oidTwo, Ref: "refs/heads/main"},
					{Old: zeroOID, New: oidTwo, Ref: "refs/heads/other"},
				},
				Capabilities: strings.Fields(gitCaps),
			},
		},
		{
			name: "shallow lines, then a command with a trailing newline",
			body: pkts(t, "shallow "+oidOne, oidOne+" "+oidTwo+" refs/heads/main\x00 report-status\n", ""),
			want: ReceivePackRequest{
				Shallow:      []string{oidOne},
				Commands:     []Command{{Old: oidOne, New: oidTwo, Ref: "refs/heads/main"}},
				Capabilities: []string{"report-status"},
			},
		},
		{name: "a flush alone", body: pkts(t, ""), want: ReceivePackRequest{FlushOnly: true}},
		{name: "a push certificate", body: pkts(t, "push-cert\x00 report-status\n", "certificate version 0.1\n"), want: ReceivePackRequest{PushCert: true}},
		{name: "cut before the flush", body: pkts(t, oidOne+" "+oidTwo+" refs/heads/main\x00"+gitCaps), wantErr: ErrShortPkt},
		{name: "a command of two fields", body: pkts(t, oidOne+" refs/heads/main", ""), wantErr: ErrMalformedRequest},
		{name: "capabilities on the second command", body: pkts(t, oidOne+" "+oidTwo+" refs/heads/a", oidOne+" "+oidTwo+" refs/heads/b\x00 quiet", ""), wantErr: ErrMalformedRequest},
		{name: "a shallow line after a command", body: pkts(t, oidOne+" "+oidTwo+" refs/heads/a", "shallow "+oidOne, ""), wantErr: ErrMalformedRequest},
		{name: "a protocol v2 delimiter", body: []byte("0001"), wantErr: ErrMalformedRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := append([]byte{}, tc.body...)
			if !errors.Is(tc.wantErr, ErrShortPkt) {
				body = append(body, "PACK-bytes-never-read"...)
			}
			got, n, err := ParseReceivePackRequest(body)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if n != len(tc.body) && !got.PushCert {
				t.Errorf("consumed %d bytes, want %d (the command section only)", n, len(tc.body))
			}
			if !equalRequest(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseReceivePackRequest_Bounds(t *testing.T) {
	t.Parallel()
	shallow := make([]string, 0, MaxShallowLines+2)
	for range MaxShallowLines + 1 {
		shallow = append(shallow, "shallow "+oidOne)
	}
	if _, _, err := ParseReceivePackRequest(pkts(t, append(shallow, "")...)); !errors.Is(err, ErrMalformedRequest) {
		t.Errorf("%d shallow lines: err = %v, want ErrMalformedRequest", len(shallow), err)
	}
	cmds := make([]string, 0, MaxCommands+2)
	for range MaxCommands + 1 {
		cmds = append(cmds, oidOne+" "+oidTwo+" refs/heads/x")
	}
	if _, _, err := ParseReceivePackRequest(pkts(t, append(cmds, "")...)); !errors.Is(err, ErrMalformedRequest) {
		t.Errorf("%d commands: err = %v, want ErrMalformedRequest", len(cmds), err)
	}
}

func equalRequest(a, b ReceivePackRequest) bool {
	return a.PushCert == b.PushCert && a.FlushOnly == b.FlushOnly &&
		strings.Join(a.Shallow, ",") == strings.Join(b.Shallow, ",") &&
		strings.Join(a.Capabilities, ",") == strings.Join(b.Capabilities, ",") &&
		len(a.Commands) == len(b.Commands) && func() bool {
		for i := range a.Commands {
			if a.Commands[i] != b.Commands[i] {
				return false
			}
		}
		return true
	}()
}

func TestDecideReceivePack(t *testing.T) {
	t.Parallel()
	caps := strings.Fields(gitCaps)
	one := func(c Command) []Command { return []Command{c} }
	update := Command{Old: oidOne, New: oidTwo, Ref: "refs/heads/feature-x"}
	for _, tc := range []struct {
		name   string
		req    ReceivePackRequest
		branch string
		allow  bool
	}{
		{name: "an update of the session's branch", req: ReceivePackRequest{Commands: one(update), Capabilities: caps}, branch: "feature-x", allow: true},
		{name: "the branch's creation", req: ReceivePackRequest{Commands: one(Command{Old: zeroOID, New: oidTwo, Ref: "refs/heads/feature-x"}), Capabilities: caps}, branch: "feature-x", allow: true},
		{name: "no capabilities at all", req: ReceivePackRequest{Commands: one(update)}, branch: "feature-x", allow: true},
		{name: "a shallow push", req: ReceivePackRequest{Shallow: []string{oidOne}, Commands: one(update)}, branch: "feature-x", allow: true},
		{name: "the probe before a chunked push", req: ReceivePackRequest{FlushOnly: true}, branch: "feature-x", allow: true},
		{name: "a sha256 update", req: ReceivePackRequest{Commands: one(Command{Old: strings.Repeat("a", 64), New: strings.Repeat("b", 64), Ref: "refs/heads/feature-x"}), Capabilities: []string{"object-format=sha256"}}, branch: "feature-x", allow: true},
		{name: "another branch", req: ReceivePackRequest{Commands: one(Command{Old: oidOne, New: oidTwo, Ref: "refs/heads/main"})}, branch: "feature-x"},
		{name: "a branch the session's branch prefixes", req: ReceivePackRequest{Commands: one(Command{Old: oidOne, New: oidTwo, Ref: "refs/heads/feature-x-2"})}, branch: "feature-x"},
		{name: "a branch below the session's branch", req: ReceivePackRequest{Commands: one(Command{Old: oidOne, New: oidTwo, Ref: "refs/heads/feature-x/y"})}, branch: "feature-x"},
		{name: "a tag of the branch's name", req: ReceivePackRequest{Commands: one(Command{Old: zeroOID, New: oidTwo, Ref: "refs/tags/feature-x"})}, branch: "feature-x"},
		{name: "the branch in another case", req: ReceivePackRequest{Commands: one(Command{Old: oidOne, New: oidTwo, Ref: "refs/heads/Feature-X"})}, branch: "feature-x"},
		{name: "a deletion of the session's branch", req: ReceivePackRequest{Commands: one(Command{Old: oidOne, New: zeroOID, Ref: "refs/heads/feature-x"})}, branch: "feature-x"},
		{name: "second command foreign", req: ReceivePackRequest{Commands: []Command{update, {Old: zeroOID, New: oidTwo, Ref: "refs/heads/main"}}, Capabilities: caps}, branch: "feature-x"},
		{name: "the same command twice", req: ReceivePackRequest{Commands: []Command{update, update}}, branch: "feature-x"},
		{name: "no command and no flush-only", req: ReceivePackRequest{}, branch: "feature-x"},
		{name: "push-options asked for", req: ReceivePackRequest{Commands: one(update), Capabilities: append([]string{"push-options"}, caps...)}, branch: "feature-x"},
		{name: "delete-refs asked for", req: ReceivePackRequest{Commands: one(update), Capabilities: []string{"delete-refs"}}, branch: "feature-x"},
		{name: "an unknown capability", req: ReceivePackRequest{Commands: one(update), Capabilities: []string{"report-status", "something-new"}}, branch: "feature-x"},
		{name: "a signed push certificate", req: ReceivePackRequest{PushCert: true}, branch: "feature-x"},
		{name: "an abbreviated object id", req: ReceivePackRequest{Commands: one(Command{Old: oidOne[:12], New: oidTwo, Ref: "refs/heads/feature-x"})}, branch: "feature-x"},
		{name: "an uppercase object id", req: ReceivePackRequest{Commands: one(Command{Old: oidOne, New: strings.ToUpper(oidTwo), Ref: "refs/heads/feature-x"})}, branch: "feature-x"},
		{name: "a sha1 id under the sha256 format", req: ReceivePackRequest{Commands: one(update), Capabilities: []string{"object-format=sha256"}}, branch: "feature-x"},
		{name: "an unknown object format", req: ReceivePackRequest{Commands: one(update), Capabilities: []string{"object-format=md5"}}, branch: "feature-x"},
		{name: "a malformed shallow id", req: ReceivePackRequest{Shallow: []string{"HEAD"}, Commands: one(update)}, branch: "feature-x"},
		{name: "no session branch", req: ReceivePackRequest{Commands: one(Command{Old: oidOne, New: oidTwo, Ref: "refs/heads/"})}, branch: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := DecideReceivePack(tc.req, tc.branch)
			if tc.allow && err != nil {
				t.Fatalf("refused: %v", err)
			}
			var refusal *RefusalError
			if !tc.allow && !errors.As(err, &refusal) {
				t.Fatalf("err = %v, want a refusal", err)
			}
		})
	}
}

func TestFilterAdvertisement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		caps     string
		wantCaps string
	}{
		{name: "git's own receive-pack", caps: gitAdvertCaps, wantCaps: "report-status report-status-v2 side-band-64k quiet atomic ofs-delta object-format=sha1 agent=git/2.54.0-Darwin"},
		{name: "push options, a push certificate nonce and an unknown capability", caps: "report-status push-options push-cert=1700000000-abc delete-refs no-thin something-new side-band-64k", wantCaps: "report-status side-band-64k"},
		{name: "nothing allowed", caps: "push-options", wantCaps: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			head := pkts(t, "# service=git-receive-pack\n", "", oidOne+" refs/heads/main\x00"+tc.caps+"\n")
			rest := pkts(t, oidTwo+" refs/heads/other\n", "")
			out, n, err := FilterAdvertisementHead(append(append([]byte{}, head...), rest...))
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if n != len(head) {
				t.Fatalf("consumed %d bytes, want the head's %d", n, len(head))
			}
			want := pkts(t, "# service=git-receive-pack\n", "", oidOne+" refs/heads/main\x00"+tc.wantCaps+"\n")
			if !bytes.Equal(out, want) {
				t.Fatalf("out = %q, want %q", out, want)
			}
		})
	}
}

func TestFilterAdvertisementHead_Refusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		head    []byte
		wantErr error
	}{
		{name: "an upload-pack advertisement", head: pkts(t, "# service=git-upload-pack\n", "", oidOne+" HEAD\x00multi_ack\n"), wantErr: ErrMalformedPkt},
		{name: "no flush after the service line", head: pkts(t, "# service=git-receive-pack\n", oidOne+" refs/heads/main\x00quiet\n"), wantErr: ErrMalformedPkt},
		{name: "no capabilities on the first ref", head: pkts(t, "# service=git-receive-pack\n", "", oidOne+" refs/heads/main\n"), wantErr: ErrMalformedPkt},
		{name: "no ref at all", head: pkts(t, "# service=git-receive-pack\n", "", ""), wantErr: ErrMalformedPkt},
		{name: "cut inside the first ref", head: pkts(t, "# service=git-receive-pack\n", "", oidOne+" refs/heads/main\x00quiet\n")[:40], wantErr: ErrShortPkt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := FilterAdvertisementHead(tc.head); !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

// FuzzParseReceivePackRequest holds the parser and the decision to two
// properties on any input: neither panics, and whatever the decision lets
// through is a flush-only probe or exactly one non-deleting update of the
// session's branch.
func FuzzParseReceivePackRequest(f *testing.F) {
	for _, seed := range [][]byte{
		pkts(f, zeroOID+" "+oidOne+" refs/heads/main\x00"+gitCaps, ""),
		pkts(f, oidOne+" "+oidTwo+" refs/heads/main\x00"+gitCaps, zeroOID+" "+oidTwo+" refs/heads/other", ""),
		pkts(f, "shallow "+oidOne, oidOne+" "+oidTwo+" refs/heads/main\x00 report-status", ""),
		pkts(f, ""),
		pkts(f, "push-cert\x00 report-status\n", "certificate version 0.1\n", "push-cert-end\n", ""),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		req, n, err := ParseReceivePackRequest(body)
		if err != nil {
			return
		}
		if n > len(body) {
			t.Fatalf("consumed %d of %d bytes", n, len(body))
		}
		if DecideReceivePack(req, "main") != nil {
			return
		}
		if req.FlushOnly {
			return
		}
		if len(req.Commands) != 1 || req.Commands[0].Ref != "refs/heads/main" || strings.Trim(req.Commands[0].New, "0") == "" || req.PushCert {
			t.Fatalf("let through %+v", req)
		}
	})
}
