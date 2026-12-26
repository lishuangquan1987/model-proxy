package server

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/lishuangquan/model-proxy/internal/core"
	"github.com/lishuangquan/model-proxy/internal/gateway"
)

type providerModelsView struct {
	Models    []providerModelView `json:"models"`
	Disabled  []string            `json:"disabled"`
	Aliases   map[string]string   `json:"aliases"`
	Source    core.Source         `json:"source"`
	FetchedAt time.Time           `json:"fetchedAt"`
}

type providerModelView struct {
	ID            string                    `json:"id"`
	Name          string                    `json:"name"`
	ContextWindow int                       `json:"contextWindow"`
	MaxOutput     int                       `json:"maxOutput"`
	Capabilities  providerModelCapabilities `json:"capabilities"`
}

type providerModelCapabilities struct {
	Images    bool     `json:"images"`
	Tools     bool     `json:"tools"`
	Reasoning bool     `json:"reasoning"`
	Efforts   []string `json:"efforts"`
}

func providerModelsHandler(cfg *gateway.ConfigStore, svc core.Service, providerID string) gin.HandlerFunc {
	return func(c *gin.Context) {
		cat, err := svc.Catalog(c.Request.Context(), providerID)
		if err != nil {
			writeAPIError(c, err)
			return
		}
		policy := cfg.Get().Models[providerID]
		view := providerModelsView{
			Models:    make([]providerModelView, 0, len(cat.Models)),
			Disabled:  append([]string{}, policy.Disabled...),
			Aliases:   make(map[string]string, len(policy.Aliases)),
			Source:    cat.Source,
			FetchedAt: cat.FetchedAt,
		}
		for alias, target := range policy.Aliases {
			view.Aliases[alias] = target
		}
		for _, m := range cat.Models {
			view.Models = append(view.Models, providerModelView{
				ID:            m.ID,
				Name:          m.Name,
				ContextWindow: m.ContextWindow,
				MaxOutput:     m.MaxOutput,
				Capabilities: providerModelCapabilities{
					Images:    m.Capabilities.Images,
					Tools:     m.Capabilities.Tools,
					Reasoning: m.Capabilities.Reasoning,
					Efforts:   append([]string{}, m.Capabilities.Efforts...),
				},
			})
		}
		c.JSON(http.StatusOK, view)
	}
}
