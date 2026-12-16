package model

// Account 是一个真实的站方账号: 跨渠道, 跨 key 的身份与出口归属。
// 同一真实账号的多把 key, 多个渠道(如同一账号的 Claude 与 Codex 渠道)绑到同一个账号上, 共享身份;
// 改名, 换 key, 换渠道都不改变身份, 真实换成另一个站方账号时新建账号。
// 两个命名空间是 Claude Code 与 Codex CLI 身份派生的稳定输入, 创建后不可修改:
// 改了它, device / session / installation 就会整体换成另一套, 站方看到的是一台新机器。
type Account struct {
	ID              int    `json:"id" gorm:"primaryKey"`                   // 账号主键。
	Name            string `json:"name" gorm:"unique;not null"`            // 显示名, 全局唯一。
	Site            string `json:"site"`                                   // 站方主体, 通常是上游域名。
	ProxyURL        string `json:"proxy_url"`                              // 账号自有出口; 严格渠道必填, 不可用时不回落。
	ClaudeNamespace string `json:"claude_namespace" gorm:"not null"`       // Claude Code 身份派生命名空间, 创建后不可改。
	CodexNamespace  string `json:"codex_namespace" gorm:"not null"`        // Codex CLI 身份派生命名空间, 创建后不可改。
	Remark          string `json:"remark"`                                 // 备注。
}
