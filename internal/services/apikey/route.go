package apikey

import (
	"github.com/gin-gonic/gin"

	"github.com/Bauagg/middleware-skill-ai/internal/pkg/apperror"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/userctx"
	"github.com/Bauagg/middleware-skill-ai/internal/pkg/uuidparam"
)

// RegisterRoutes mendaftarkan endpoint secret key. Hanya bisa dikelola dari
// web middleware (token login): request yang masuk lewat secret key atau
// X-API-Key tidak boleh membuat atau menghapus key.
func RegisterRoutes(rg *gin.RouterGroup, h *Controller) {
	rg.Use(userctx.Require(), loginOnly)
	rg.GET("", h.List)
	rg.POST("", h.Create)
	rg.DELETE("/:id", uuidparam.Require("id"), h.Delete)
}

func loginOnly(c *gin.Context) {
	if !userctx.FromToken(c.Request.Context()) {
		apperror.Handle(c, apperror.NewForbidden("Secret key hanya bisa dikelola dari halaman Profil di web middleware"))
		c.Abort()
		return
	}
	c.Next()
}
