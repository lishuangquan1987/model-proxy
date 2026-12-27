package core

// EffortForBudget 把通用 thinking 预算映射成 low/medium/high/xhigh/max 之一。若模型声明了
// allowed 档位集合，只在其中按层级距离选最近档位；集合里无已知档位时返回空串而不发
// 模型不支持的 effort。wanted 自身在集合内时优先保留。
func EffortForBudget(budget int, allowed []string) string {
	if budget <= 0 {
		return ""
	}
	wanted := "low"
	switch {
	case budget <= 2000:
		wanted = "low"
	case budget <= 8000:
		wanted = "medium"
	case budget <= 24000:
		wanted = "high"
	case budget <= 64000:
		wanted = "xhigh"
	default:
		wanted = "max"
	}
	if len(allowed) == 0 {
		return wanted
	}
	ladder := []string{"low", "medium", "high", "xhigh", "max"}
	target := 0
	for i, level := range ladder {
		if level == wanted {
			target = i
			break
		}
	}
	best, bestDist := "", -1
	for _, candidate := range allowed {
		for i, level := range ladder {
			if candidate != level {
				continue
			}
			dist := i - target
			if dist < 0 {
				dist = -dist
			}
			if best == "" || dist < bestDist {
				best, bestDist = candidate, dist
			}
		}
	}
	return best
}
