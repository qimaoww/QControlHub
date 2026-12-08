package core

const (
	NodeIPModeAuto       = "auto"
	NodeIPModeInterface  = "interface"
	NodeIPModeProbe      = "probe"
	NodeIPModeLabel      = "node_ip_mode"
	NodeIPInterfaceLabel = "node_ip_interface"
)

type NodeIP struct {
	Address   string `json:"address"`
	Source    string `json:"source"`
	Interface string `json:"interface,omitempty"`
}
