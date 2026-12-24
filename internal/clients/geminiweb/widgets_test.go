package geminiweb

import "testing"

func TestStripWidgets(t *testing.T) {
	const widget = "<TemplateWidget header_title=\"Simulasi Kas > Ekspansi\" templateName=\"budget\" component_placeholder_id=\"im_5c9\">\n```json\n{\"income\": 3330300}\n```\n</TemplateWidget>"
	const suggestions = "<ElicitationsGroup message=\"Mau lanjut?\">\n<Elicitation label=\"Hitung\" query=\"Berapa lama?\"/>\n</ElicitationsGroup>"
	cases := []struct {
		name, in, want string
		lost           bool
	}{
		{"widget dan saran", "Laba Rp3.330.300.\n\n" + widget + "\n\n*Estimasi.*\n\n" + suggestions, "Laba Rp3.330.300.\n\n*Estimasi.*", true},
		{"hanya saran", "Jawaban.\n\n" + suggestions, "Jawaban.", false},
		{"saran terpotong", "Jawaban.\n<ElicitationsGroup message=\"Mau\">\n<Elicitation", "Jawaban.", false},
		{"hanya widget", widget, "", true},
		{"dua widget", "A\n" + widget + "\nB\n" + widget, "A\n\nB", true},
		{"widget tanpa isi", "A <Chart component_placeholder_id=\"x\"/> B", "A  B", true},
		{"widget terpotong", "A <Chart component_placeholder_id=\"x\">{", "A", true},
		{"kode JSX dibiarkan", "```jsx\n<Button label=\"Beli\">Beli</Button>\n```", "```jsx\n<Button label=\"Beli\">Beli</Button>\n```", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, lost := StripWidgets(tc.in)
			if got != tc.want || lost != tc.lost {
				t.Fatalf("got %q, %v; want %q, %v", got, lost, tc.want, tc.lost)
			}
		})
	}
}
