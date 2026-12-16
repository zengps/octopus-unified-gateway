package model

import "fmt"

type APIKey struct {
	ID              int      `json:"id" gorm:"primaryKey"`
	Name            string   `json:"name" gorm:"not null"`
	APIKey          string   `json:"api_key" gorm:"not null"`
	Enabled         bool     `json:"enabled" gorm:"default:true"`
	ExpireAt        int64    `json:"expire_at,omitempty"`
	MaxCost         float64  `json:"max_cost,omitempty"`
	SupportedModels []string `json:"supported_models" gorm:"serializer:json"` // 允许访问的分组名称, 空表示不限制; 以 JSON 数组存储, 读写两侧都无需再拆分隔符。
	// ClientProfile 是入站客户端兼容档: 空表示原样转发; omp 开启工具名往返, 历史过滤与 metadata 兼容层。
	// 它处理的是"客户端是谁", 与渠道伪装("对站方装成谁")无关, 故挂在 API Key 上。
	ClientProfile string `json:"client_profile"`
}

// ClientProfileOMP 是 omp 客户端兼容档。
const ClientProfileOMP = "omp"

// Validate 校验客户端兼容档取值。
func (k *APIKey) Validate() error {
	switch k.ClientProfile {
	case "", ClientProfileOMP:
		return nil
	default:
		return fmt.Errorf("invalid client_profile %q; expected empty or %q", k.ClientProfile, ClientProfileOMP)
	}
}
