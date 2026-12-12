package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestEmbeddedSDKComponentHarness(t *testing.T) {
	dir := t.TempDir()
	core := filepath.Join(dir, "core")
	if err := os.MkdirAll(core, 0o755); err != nil {
		t.Fatal(err)
	}
	app := `mod app
@style(
    .greeting { color: green; }
)
export component App() {
    state name = "initial"
    state greeting = "Waiting"
    submit := func() {
        greeting = @js[string](window.prompt("Confirm name", $name))
    }
    return (
        <form onSubmit={submit}>
            <input bind={name} />
            <button type="submit">Greet</button>
            <p class="greeting">{greeting}</p>
        </form>
    )
}
`
	if err := os.WriteFile(filepath.Join(core, "App.gox"), []byte(app), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := NewBuilder(dir)
	if err != nil {
		t.Fatal(err)
	}
	b.ForceEmbeddedSDK = true
	if _, err := b.Build(filepath.Join(dir, "app"), false); err != nil {
		t.Fatal(err)
	}

	test := `package app

import (
    "regexp"
    "strings"
    "testing"

    goxrt "github.com/newoxanamerym/GoVex/pkg/runtime"
)

type promptStub struct {
    calls int
    vars map[string]any
}

func (*promptStub) ExecJS(string, map[string]any) {}
func (s *promptStub) EvalJS(_ string, vars map[string]any) (any, error) {
    s.calls++
    s.vars = vars
    return "Hello Ada", nil
}

func TestGreeting(t *testing.T) {
    stub := &promptStub{}
    h, err := goxrt.MountTestComponent(func(ctx *goxrt.Context) goxrt.Component {
        return NewApp(ctx)
    }, stub)
    if err != nil { t.Fatal(err) }
    if !strings.Contains(h.RenderedHTML(), "Waiting") || !strings.Contains(h.CollectedCSS(), ".greeting") {
        t.Fatalf("missing initial content or component styles: %s / %s", h.RenderedHTML(), h.CollectedCSS())
    }
    match := regexp.MustCompile("data-gox-on-submit=\"([^\"]+)\"").FindStringSubmatch(h.RenderedHTML())
    if len(match) != 2 || !h.SetBind("name", "Ada") {
        t.Fatalf("missing submit ID or binding: %s", h.RenderedHTML())
    }
    ok, err := h.Dispatch(match[1])
    if !ok || err != nil || !strings.Contains(h.RenderedHTML(), "Hello Ada") ||
        stub.calls != 1 || stub.vars["name"] != "Ada" {
        t.Fatalf("dispatch %v/%v, HTML %s, bridge %+v", ok, err, h.RenderedHTML(), stub)
    }
}
`
	if err := os.WriteFile(filepath.Join(b.GenDir, "app", "app_harness_test.go"), []byte(test), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-count=1", "./gen/app")
	cmd.Dir = b.WorkDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("test compiled component against embedded SDK: %v\n%s", err, out)
	}
}

func TestEmbeddedSDKNumericBindHarness(t *testing.T) {
	dir := t.TempDir()
	core := filepath.Join(dir, "core")
	if err := os.MkdirAll(core, 0o755); err != nil {
		t.Fatal(err)
	}
	app := `mod app
export component App() {
    state qty = 1
    state total int64 = 0
    state volume = 0.5
    state n = 0
    return (
        <div>
            <input type="number" bind:live={qty} />
            <input type="number" bind={total} />
            <input type="range" bind:live={volume} />
            <input type="number" bind={n} />
            <p>{qty * 2}</p>
            <p>n={n}</p>
        </div>
    )
}
`
	if err := os.WriteFile(filepath.Join(core, "App.gox"), []byte(app), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := NewBuilder(dir)
	if err != nil {
		t.Fatal(err)
	}
	b.ForceEmbeddedSDK = true
	if _, err := b.Build(filepath.Join(dir, "app"), false); err != nil {
		t.Fatal(err)
	}

	test := `package app

import (
    "strings"
    "testing"

    goxrt "github.com/newoxanamerym/GoVex/pkg/runtime"
)

func TestNumericBinds(t *testing.T) {
    h, err := goxrt.MountTestComponent(func(ctx *goxrt.Context) goxrt.Component {
        return NewApp(ctx)
    }, nil)
    if err != nil { t.Fatal(err) }
    expect := func(wants ...string) {
        t.Helper()
        if err := h.Render(); err != nil { t.Fatal(err) }
        for _, want := range wants {
            if !strings.Contains(h.RenderedHTML(), want) {
                t.Fatalf("expected %q in %s", want, h.RenderedHTML())
            }
        }
    }
    expect("value=\"1\"", "value=\"0\"", "value=\"0.5\"", "<p>2</p>")

    for _, set := range [][2]string{{"qty", "21"}, {"total", "9007199254740993"}, {"volume", "0.75"}} {
        if !h.SetBind(set[0], set[1]) { t.Fatalf("missing binder %s", set[0]) }
    }
    expect("value=\"21\"", "value=\"9007199254740993\"", "value=\"0.75\"", "<p>42</p>")

    // Unparseable or partial input keeps the last valid value.
    for _, set := range [][2]string{
        {"qty", ""}, {"qty", "-"}, {"qty", "abc"}, {"qty", "2.5"}, {"qty", "99999999999999999999"},
        {"total", ""}, {"total", "1e3"},
        {"volume", ""}, {"volume", "."}, {"volume", "NaN"}, {"volume", "Inf"}, {"volume", "1e400"},
    } {
        h.SetBind(set[0], set[1])
    }
    expect("value=\"21\"", "value=\"9007199254740993\"", "value=\"0.75\"", "<p>42</p>")

    h.SetBind("qty", "-3")
    h.SetBind("volume", "1e-3")
    h.SetBind("n", "4")
    expect("value=\"-3\"", "value=\"0.001\"", "<p>-6</p>", "<p>n=4</p>")
}
`
	if err := os.WriteFile(filepath.Join(b.GenDir, "app", "app_numeric_test.go"), []byte(test), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-count=1", "./gen/app")
	cmd.Dir = b.WorkDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("test compiled component against embedded SDK: %v\n%s", err, out)
	}
}

func TestEmbeddedSDKHiddenBindHarness(t *testing.T) {
	dir := t.TempDir()
	core := filepath.Join(dir, "core")
	if err := os.MkdirAll(core, 0o755); err != nil {
		t.Fatal(err)
	}
	app := `mod app
export component App() {
    state show = false
    state secret = ""
    return (
        <div>
            <input type="checkbox" aria-label="Show" bind:live={show} />
            @go(
                if show {
                    <input aria-label="Secret" bind={secret} />
                }
            )
            <p>secret={secret}</p>
        </div>
    )
}
`
	if err := os.WriteFile(filepath.Join(core, "App.gox"), []byte(app), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := NewBuilder(dir)
	if err != nil {
		t.Fatal(err)
	}
	b.ForceEmbeddedSDK = true
	if _, err := b.Build(filepath.Join(dir, "app"), false); err != nil {
		t.Fatal(err)
	}

	test := `package app

import (
    "strings"
    "testing"

    goxrt "github.com/newoxanamerym/GoVex/pkg/runtime"
)

func TestHiddenBind(t *testing.T) {
    h, err := goxrt.MountTestComponent(func(ctx *goxrt.Context) goxrt.Component {
        return NewApp(ctx)
    }, nil)
    if err != nil { t.Fatal(err) }
    render := func(want string) {
        t.Helper()
        if err := h.Render(); err != nil { t.Fatal(err) }
        if !strings.Contains(h.RenderedHTML(), want) {
            t.Fatalf("expected %q in %s", want, h.RenderedHTML())
        }
    }
    if h.SetBind("secret", "crafted") {
        t.Fatalf("hidden input accepted a bind: %s", h.RenderedHTML())
    }
    render("secret=</p>")

    if !h.SetBind("show", "true") { t.Fatal("missing show binder") }
    render("data-gox-bind=\"secret\"")
    if !h.SetBind("secret", "Ada") { t.Fatal("visible input rejected its bind") }
    render("secret=Ada</p>")

    h.SetBind("show", "false")
    render("secret=Ada</p>")
    if h.SetBind("secret", "crafted") {
        t.Fatalf("input hidden again accepted a bind: %s", h.RenderedHTML())
    }
    render("secret=Ada</p>")
}
`
	if err := os.WriteFile(filepath.Join(b.GenDir, "app", "app_hidden_bind_test.go"), []byte(test), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-count=1", "./gen/app")
	cmd.Dir = b.WorkDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("test compiled component against embedded SDK: %v\n%s", err, out)
	}
}
