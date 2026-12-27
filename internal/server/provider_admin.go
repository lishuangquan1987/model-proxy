package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/provideradmin"
)

// ProviderAdmin 是配置声明型 Provider 的界面管理能力；生产路径由 provideradmin.Manager 实现。
type ProviderAdmin interface {
	DynamicIDs() []string
	IsCustom(id string) bool
	Definition(id string) (provideradmin.Definition, error)
	Create(ctx context.Context, def provideradmin.Definition) (string, error)
	Update(ctx context.Context, id string, def provideradmin.Definition) error
	Delete(id string) error
}

func providerAdminCreateHandler(admin ProviderAdmin) gin.HandlerFunc {
	return func(c *gin.Context) {
		def, err := decodeProviderDefinition(c)
		if err != nil {
			writeProviderAdminError(c, err)
			return
		}
		id, err := admin.Create(c.Request.Context(), def)
		if err != nil {
			writeProviderAdminError(c, err)
			return
		}
		c.JSON(http.StatusCreated, gin.H{"id": id})
	}
}

func providerAdminUpdateHandler(admin ProviderAdmin) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := strings.TrimSpace(c.Param("id"))
		def, err := decodeProviderDefinition(c)
		if err != nil {
			writeProviderAdminError(c, err)
			return
		}
		if def.ID != "" && def.ID != id {
			writeProviderAdminError(c, &core.Error{Code: core.CodeInvalidRequest, Message: "请求体中的 id 必须与 URL 中的 Provider ID 一致"})
			return
		}
		def.ID = id
		if err := admin.Update(c.Request.Context(), id, def); err != nil {
			writeProviderAdminError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"id": id})
	}
}

func providerAdminDeleteHandler(admin ProviderAdmin) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := strings.TrimSpace(c.Param("id"))
		if err := admin.Delete(id); err != nil {
			writeProviderAdminError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"id": id, "deleted": true})
	}
}

func providerAdminDefinitionHandler(admin ProviderAdmin) gin.HandlerFunc {
	return func(c *gin.Context) {
		def, err := admin.Definition(strings.TrimSpace(c.Param("id")))
		if err != nil {
			writeProviderAdminError(c, err)
			return
		}
		c.JSON(http.StatusOK, def)
	}
}

func writeProviderAdminError(c *gin.Context, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": gin.H{
			"code":    string(core.CodeInvalidRequest),
			"message": "request body too large (limit 1 MiB)",
		}})
		return
	}
	writeAPIError(c, err)
}

func decodeProviderDefinition(c *gin.Context) (provideradmin.Definition, error) {
	var def provideradmin.Definition
	body, err := c.GetRawData()
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return def, &core.Error{Code: core.CodeInvalidRequest, Message: "request body too large (limit 1 MiB)", Cause: maxErr}
		}
		return def, &core.Error{Code: core.CodeInvalidRequest, Message: "读取请求体失败"}
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return def, &core.Error{Code: core.CodeInvalidRequest, Message: "request body must be a JSON object"}
	}
	if err := json.Unmarshal(trimmed, &def); err != nil {
		var ce *core.Error
		if errors.As(err, &ce) {
			return def, ce
		}
		return def, &core.Error{Code: core.CodeInvalidRequest, Message: "Provider 定义不是合法 JSON"}
	}
	return def, nil
}
