//go:build !js

package ui

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	mgo "github.com/egoist/mygo/ui"
	"github.com/lishuangquan1987/mygo-antdesign/v2/ant"
)

type providerModelsView struct {
	Models    []providerModel `json:"models"`
	Source    string          `json:"source"`
	FetchedAt time.Time       `json:"fetchedAt"`
}

type providerModel struct {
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

func (a *App) resetProviderModels() {
	a.modelsGen++
	a.modelsFor = ""
	a.modelsLoaded = false
	a.modelsLoading = false
	a.modelsErr = ""
	a.modelsData = providerModelsView{}
	a.modelsRev.Set(a.modelsRev.Peek() + 1)
}

func (a *App) requestProviderModels(id string) {
	if a.ctx == nil || id == "" {
		return
	}
	a.modelsGen++
	gen := a.modelsGen
	a.modelsFor = id
	a.modelsLoading = true
	a.modelsErr = ""
	a.modelsRev.Set(a.modelsRev.Peek() + 1)
	go func() {
		reqCtx, cancel := context.WithTimeout(a.ctx, 8*time.Second)
		defer cancel()
		var view providerModelsView
		err := a.client.doJSON(reqCtx, http.MethodGet, "/api/providers/"+id+"/models", nil, &view)
		a.postUI(func() {
			if gen != a.modelsGen || a.modelsFor != id {
				return
			}
			a.modelsLoading = false
			if err != nil {
				a.modelsErr = err.Error()
			} else {
				a.modelsData = view
				a.modelsLoaded = true
				a.modelsErr = ""
			}
			a.modelsRev.Set(a.modelsRev.Peek() + 1)
		})
	}()
}

func (a *App) loadProviderModels(id string) {
	if id == "" || a.modelsLoading {
		return
	}
	if a.modelsFor == id && a.modelsLoaded && a.modelsErr == "" {
		return
	}
	a.requestProviderModels(id)
}

func modelCapabilityText(c providerModelCapabilities) string {
	parts := make([]string, 0, 4)
	if c.Tools {
		parts = append(parts, "工具")
	}
	if c.Images {
		parts = append(parts, "图片")
	}
	if c.Reasoning {
		parts = append(parts, "推理")
	}
	if len(c.Efforts) > 0 {
		parts = append(parts, "档位："+strings.Join(c.Efforts, ", "))
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, " / ")
}

func capacityText(n int) string {
	if n <= 0 {
		return "—"
	}
	return formatInt(n)
}

func (a *App) providerModelsTab(p providerState, t *mgo.Theme) {
	mgo.Dynamic(func() {
		_ = a.modelsRev.Get()
		if a.modelsLoading {
			ant.Spinner(ant.SpinnerTip("正在读取模型列表…"))
			return
		}
		if a.modelsErr != "" && !a.modelsLoaded {
			ant.Alert("无法加载模型列表", ant.AlertType(ant.StatusError), ant.AlertDescription(a.modelsErr))
			ant.Button("重试模型", ant.OnClick(func() { a.requestProviderModels(p.ID) }))
			return
		}
		if a.modelsFor != p.ID || !a.modelsLoaded {
			ant.Spinner(ant.SpinnerTip("正在读取模型列表…"))
			return
		}
		if a.modelsErr != "" {
			ant.Alert("模型刷新失败，当前显示上次结果", ant.AlertType(ant.StatusWarning),
				ant.AlertDescription(a.modelsErr))
		}
		mgo.Row().Style(style.Width(style.Fill), style.Gap(t.Space(2)), style.Align(style.Center)).Children(func() {
			ant.Title(fmt.Sprintf("模型列表（%d）", len(a.modelsData.Models)), ant.H5)
			mgo.Box().Style(style.Grow(1))
			ant.Button("刷新模型", ant.ButtonIcon(ant.Reload), ant.OnClick(func() {
				a.requestProviderModels(p.ID)
			}))
		})
		source := a.modelsData.Source
		if source == "" {
			source = "—"
		}
		hint("目录来源：" + source + "；模型目录只在打开页签或点击刷新时读取。")
		rows := make([][]string, 0, len(a.modelsData.Models))
		for _, m := range a.modelsData.Models {
			rows = append(rows, []string{
				m.ID, m.Name, capacityText(m.ContextWindow), capacityText(m.MaxOutput),
				modelCapabilityText(m.Capabilities),
			})
		}
		ant.Table([]ant.TableColumn{
			{Title: "模型 ID"},
			{Title: "名称"},
			{Title: "上下文"},
			{Title: "最大输出"},
			{Title: "能力"},
		}, rows, ant.TableSize(ant.Small), ant.TableEmpty("该 Provider 当前没有可用模型"))
	})
}
