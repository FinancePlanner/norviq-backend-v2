package export

import (
	"bytes"
	"image/png"
	"strings"
	"testing"
)

func previewOps(m MarketImage) (*RecordingSurface, string) {
	r := &RecordingSurface{W: ogW, H: ogH}
	drawComparisonPreview(r, m)
	var all []string
	for _, op := range r.Ops {
		if op.Kind == "text" {
			all = append(all, op.Text)
		}
	}
	return r, strings.Join(all, "\n")
}

func TestComparisonPreviewFits(t *testing.T) {
	for _, n := range []int{2, 3} {
		r, all := previewOps(sampleComparison(n))
		for _, want := range []string{"NVDA", "LONGER.B", "Not financial advice", "$3.41T", "Market value", "Last 12 months", "Revenue", "$361.81B", "Net income", "Forward P/E", "14.5×", "Close of 29 December 2026", "norviq.org"} {
			if !strings.Contains(all, want) {
				t.Errorf("%d companies: %q is missing", n, want)
			}
		}
		type span struct {
			x0, x1 float64
			text   string
		}
		lines := map[float64][]span{}
		for _, op := range r.Ops {
			if op.Kind != "text" {
				continue
			}
			w := r.Measure(op.Font, op.Size, op.Text)
			x := alignedX(op.X, w, Align(op.W))
			if x < margin-1 || x+w > ogW-margin+1 || op.Y < 40 || op.Y > ogH-40 {
				t.Errorf("%d companies: %q leaves the canvas: x %.0f to %.0f, y %.0f", n, op.Text, x, x+w, op.Y)
			}
			for _, o := range lines[op.Y] {
				if min(o.x1, x+w)-max(o.x0, x) > 0.5 {
					t.Errorf("%d companies: %q overlaps %q", n, op.Text, o.text)
				}
			}
			lines[op.Y] = append(lines[op.Y], span{x, x + w, op.Text})
		}
	}
}

// Names are shown when all of them fit, symbols otherwise.
func TestComparisonPreviewNames(t *testing.T) {
	m := sampleComparison(2)
	if _, all := previewOps(m); strings.Contains(all, "NVIDIA") || strings.Contains(all, "…") {
		t.Errorf("a long name: %s", all)
	}
	m.Comparison.Companies[1].Name = "Rivian"
	if _, all := previewOps(m); !strings.Contains(all, "NVIDIA Corporation") || strings.Contains(all, "NVDA") {
		t.Errorf("short names: %s", all)
	}
}

// The date gives way before the disclaimer does.
func TestComparisonPreviewKeepsItsDisclaimer(t *testing.T) {
	m := sampleComparison(2)
	m.Note = "Fontes: SEC, Finnhub. Não é aconselhamento financeiro."
	for _, date := range []string{"28 de dezembro de 2026, 11:00 em Nova Iorque, mercado aberto", strings.Repeat("28 de dezembro de 2026 ", 9)} {
		m.Date = date
		if _, all := previewOps(m); !strings.Contains(all, "  ·  Não é aconselhamento financeiro") {
			t.Errorf("%s", all)
		}
	}
}

func TestRenderComparisonPreview(t *testing.T) {
	m := sampleComparison(3)
	m.Comparison.Companies[0].Logo = testLogo(t, 60, 40)
	b, err := RenderComparisonPreview(m)
	if err != nil {
		t.Fatal(err)
	}
	if cfg, err := png.DecodeConfig(bytes.NewReader(b)); err != nil || cfg.Width != ogW || cfg.Height != ogH {
		t.Errorf("%d×%d, %v", cfg.Width, cfg.Height, err)
	}
}
