package apikey

// CreateInput adalah body POST /api/api-keys.
type CreateInput struct {
	Name string `json:"name" binding:"required,max=60"`
}

// Created adalah hasil POST /api/api-keys: Key hanya dikirim sekali ini.
type Created struct {
	APIKey
	Key string `json:"key"`
}
