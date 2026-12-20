// Package panel defines the data shared by command handlers and card renderers.
package panel

type View struct {
	Page          string   `json:"page"`
	Admin         bool     `json:"admin,omitempty"`
	Group         bool     `json:"group,omitempty"`
	Codex         bool     `json:"codex,omitempty"`
	CanSaveAccess bool     `json:"canSaveAccess,omitempty"`
	CanCreateChat bool     `json:"canCreateChat,omitempty"`
	Profile       string   `json:"profile,omitempty"`
	CWD           string   `json:"cwd,omitempty"`
	Minutes       *int     `json:"minutes,omitempty"`
	GlobalMinutes int      `json:"globalMinutes,omitempty"`
	Choices       []Choice `json:"choices,omitempty"`
	Users         []string `json:"users,omitempty"`
	Admins        []string `json:"admins,omitempty"`
	Groups        []string `json:"groups,omitempty"`
	GroupAllowed  bool     `json:"groupAllowed,omitempty"`
}

type Choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
}
