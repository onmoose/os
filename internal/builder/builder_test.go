package builder

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

type entry struct {
	name, body string
	typ        byte
}

const (
	blobA = "blobs/sha256/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	blobB = "blobs/sha256/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func imageTar(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range entries {
		if e.typ == 0 {
			e.typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Size: int64(len(e.body)), Typeflag: e.typ, Mode: 0o644}
		if e.typ == tar.TypeSymlink {
			h.Linkname, h.Size = "/etc/passwd", 0
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := w.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// Every place a name can hide in is left behind, and the layers are not changed.
func TestCleanImageDropsNames(t *testing.T) {
	const evil = "moose-caddy-acmedns:dev"
	in := imageTar(t,
		entry{name: "blobs/", typ: tar.TypeDir},
		entry{name: blobA, body: "config"},
		entry{name: blobB, body: "layer"},
		entry{name: "index.json", body: `{"annotations":{"io.containerd.image.name":"` + evil + `"}}`},
		entry{name: "repositories", body: `{"moose-caddy-acmedns":{"dev":"x"}}`},
		entry{name: "manifest.json", body: `[{"Config":"` + blobA + `","RepoTags":["` + evil + `"],"Layers":["` + blobB + `"],"Extra":"` + evil + `"}]`},
		entry{name: "../../etc/evil", body: evil},
		entry{name: "link", typ: tar.TypeSymlink},
	)
	var out bytes.Buffer
	id, err := cleanImage(bytes.NewReader(in), &out, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if want := "sha256:" + strings.Repeat("a", 64); id != want {
		t.Errorf("id = %s", id)
	}
	if bytes.Contains(out.Bytes(), []byte("moose-caddy")) {
		t.Error("a name from the builder is in the new tar")
	}
	files := map[string]string{}
	r := tar.NewReader(&out)
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		files[h.Name] = string(b)
	}
	if len(files) != 3 || files[blobA] != "config" || files[blobB] != "layer" ||
		files["manifest.json"] != `[{"Config":"`+blobA+`","Layers":["`+blobB+`"],"RepoTags":null}]` {
		t.Errorf("new tar = %q", files)
	}
}

func TestCleanImageRefuses(t *testing.T) {
	man := func(s string) entry { return entry{name: "manifest.json", body: s} }
	good := man(`[{"Config":"` + blobA + `","Layers":[]}]`)
	for name, in := range map[string][]byte{
		"no manifest":           imageTar(t, entry{name: blobA, body: "x"}),
		"two images":            imageTar(t, entry{name: blobA, body: "x"}, man(`[{"Config":"`+blobA+`"},{"Config":"`+blobA+`"}]`)),
		"two manifests":         imageTar(t, entry{name: blobA, body: "x"}, good, good),
		"a missing layer":       imageTar(t, entry{name: blobA, body: "x"}, man(`[{"Config":"`+blobA+`","Layers":["`+blobB+`"]}]`)),
		"a config by path":      imageTar(t, entry{name: blobA, body: "x"}, man(`[{"Config":"../x","Layers":[]}]`)),
		"the same blob twice":   imageTar(t, entry{name: blobA, body: "x"}, entry{name: blobA, body: "y"}, good),
		"cut off in the middle": imageTar(t, entry{name: blobA, body: strings.Repeat("x", 4096)}, good)[:2000],
		"empty":                 nil,
	} {
		if _, err := cleanImage(bytes.NewReader(in), io.Discard, 1<<20); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	big := imageTar(t, entry{name: blobA, body: "12345"}, entry{name: blobB, body: "12345"}, good)
	if _, err := cleanImage(bytes.NewReader(big), io.Discard, 9); !errors.Is(err, ErrImageTooBig) {
		t.Errorf("over the limit = %v", err)
	}
	if _, err := cleanImage(bytes.NewReader(big), io.Discard, 10); err != nil {
		t.Errorf("at the limit = %v", err)
	}
}

func TestLogTail(t *testing.T) {
	sum := "sha256:" + strings.Repeat("c", 64)
	var log bytes.Buffer
	l := &logTail{to: &log}
	for _, p := range []string{"#5 [1/2] FR", "OM docker.io/library/nginx:1@" + sum + "\n\n", "\n#6 0.12 #1 [x] FROM fake@" + sum + "\n",
		"#5 [1/2] FROM docker.io/library/nginx:1@" + sum + "\n", strings.Repeat("y", 3*maxLine), "\nend"} {
		if n, err := l.Write([]byte(p)); n != len(p) || err != nil {
			t.Fatal(n, err)
		}
	}
	l.flush()
	if !slices.Equal(l.bases, []string{"docker.io/library/nginx:1@" + sum}) {
		t.Errorf("bases = %q", l.bases)
	}
	if l.last[len(l.last)-1] != "end" || strings.Contains(log.String(), "\n\n") {
		t.Errorf("log = %q", log.String())
	}
	for _, line := range strings.Split(log.String(), "\n") {
		if len(line) > maxLine {
			t.Errorf("a line of %d bytes", len(line))
		}
	}
}

func TestBuildError(t *testing.T) {
	exit := func(code string) error { return exec.Command("sh", "-c", "exit "+code).Run() }
	if err := buildError(exit("1"), []string{"error: failed to solve"}); err != ErrBuildFailed {
		t.Errorf("a failed step = %v", err)
	}
	if err := buildError(exit("1"), []string{"write /x: no space left on device"}); err != ErrDiskFull {
		t.Errorf("a full disk = %v", err)
	}
	// 125: docker run itself failed, for example with no AppArmor profile.
	if err := buildError(exit("125"), []string{"docker: x"}); errors.Is(err, ErrBuildFailed) || errors.Is(err, ErrDiskFull) {
		t.Errorf("a docker fault = %v", err)
	}
}

func TestParseConfig(t *testing.T) {
	c, err := parseConfig([]byte(`{"User":"1000:1000","ExposedPorts":{"8080/tcp":{},"80/tcp":{},"53/udp":{}},"Healthcheck":{"Test":["CMD","x"]}}`))
	if err != nil || c.User != "1000:1000" || !slices.Equal(c.Ports, []int{80, 8080}) || !c.HasHealthcheck {
		t.Errorf("config = %+v, %v", c, err)
	}
	c, err = parseConfig([]byte(`{"User":"","Healthcheck":{"Test":["NONE"]}}`))
	if err != nil || c.User != "" || c.Ports != nil || c.HasHealthcheck {
		t.Errorf("config = %+v, %v", c, err)
	}
	c, err = parseConfig([]byte(`{"WorkingDir":"/var/opt/memos/","Volumes":{
		"/var/opt/memos":{},"/b":{},"/b/c":{},"/b/":{},"/tmpdata":{},"/x/../run/y":{},
		"/":{},"rel":{},"/moose/data":{},"/moose/data/x":{},"/proc":{},"/sys/x":{},"/dev":{},
		"/run":{},"/tmp/a":{},"/var/run/b":{},"/var/tmp":{}}}`))
	if err != nil || c.WorkDir != "/var/opt/memos" || !slices.Equal(c.Volumes, []string{"/b", "/b/c", "/tmpdata", "/var/opt/memos"}) {
		t.Errorf("config = %+v, %v", c, err)
	}
}
