package imagegen

// toolArgs adalah argumen tool generate_image dari model.
type toolArgs struct {
	Prompt string `json:"prompt"`
	Alt    string `json:"alt"`
}

// ListFilter adalah parameter GET /api/images.
type ListFilter struct {
	UserID string
	Query  string // cari di prompt dan alt (kosong = semua)
	Page   int
	Limit  int
}

// generationsBody adalah body POST /v1/images/generations (format OpenAI).
type generationsBody struct {
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	Size           string `json:"size"`
	N              int    `json:"n"`
	ResponseFormat string `json:"response_format"`

	// Alt bukan field OpenAI: keterangan singkat gambar untuk Galeri (opsional).
	Alt string `json:"alt"`
}
