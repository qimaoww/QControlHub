package core

import "time"

type MeasurementCleanup struct {
	IPQuality int64 `json:"ip_quality"`
	Tools     int64 `json:"tools"`
}

type MeasurementDay struct {
	Membership string `json:"membership,omitempty"`
	Date       string `json:"date"`
	Count      int    `json:"count"`
}

type MeasurementRecord struct {
	ID            string               `json:"id"`
	CreatedAt     time.Time            `json:"created_at"`
	Date          string               `json:"date"`
	Tool          string               `json:"tool"`
	Protocol      string               `json:"protocol"`
	Node1         DiagnosticEndpoint   `json:"node1"`
	Node2         DiagnosticEndpoint   `json:"node2"`
	Nodes         []DiagnosticEndpoint `json:"nodes,omitempty"`
	Regions       map[string]string    `json:"regions,omitempty"`
	Bidirectional bool                 `json:"bidirectional"`
	Reverse       bool                 `json:"reverse"`
	Family        string               `json:"family"`
	Status        string               `json:"status"`
	Value         *float64             `json:"value,omitempty"`
	Unit          string               `json:"unit,omitempty"`
}

type MeasurementPage struct {
	StartCursor string              `json:"start_cursor,omitempty"`
	EndCursor   string              `json:"end_cursor,omitempty"`
	Dates       []MeasurementDay    `json:"dates"`
	Records     []MeasurementRecord `json:"records"`
	Total       int                 `json:"total"`
	Page        int                 `json:"page"`
	Limit       int                 `json:"limit"`
	Timezone    string              `json:"timezone"`
}
