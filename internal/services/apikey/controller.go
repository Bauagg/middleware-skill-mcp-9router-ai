package apikey

import (
	"github.com/gin-gonic/gin"

	"github.com/Bauagg/middleware-skill-ai/internal/pkg/apperror"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/response"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
)

// Controller menangani request HTTP untuk secret key.
type Controller struct {
	service *Service
}

// NewController membuat controller.
func NewController(service *Service) *Controller {
	return &Controller{service: service}
}

// List menangani GET /api/api-keys: key milik user yang login.
func (h *Controller) List(c *gin.Context) {
	rows, err := h.service.List(c.Request.Context(), userctx.From(c.Request.Context()))
	if err != nil {
		apperror.Handle(c, err)
		return
	}
	response.Success(c, rows, "Berhasil mengambil secret key")
}

// Create menangani POST /api/api-keys. Key hanya ada di respons ini.
func (h *Controller) Create(c *gin.Context) {
	var in CreateInput
	if err := c.ShouldBindJSON(&in); err != nil {
		apperror.Handle(c, apperror.NewBadRequest("Validasi gagal", apperror.BindingErrors(err)...))
		return
	}
	row, err := h.service.Create(c.Request.Context(), userctx.From(c.Request.Context()), in)
	if err != nil {
		apperror.Handle(c, err)
		return
	}
	response.Created(c, row, "Secret key dibuat, salin sekarang: key tidak akan ditampilkan lagi")
}

// Delete menangani DELETE /api/api-keys/:id.
func (h *Controller) Delete(c *gin.Context) {
	if err := h.service.Delete(c.Request.Context(), userctx.From(c.Request.Context()), c.Param("id")); err != nil {
		apperror.Handle(c, err)
		return
	}
	response.Success(c, nil, "Secret key dihapus")
}
