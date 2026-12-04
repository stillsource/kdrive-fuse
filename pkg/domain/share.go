package domain

// ShareInfo is the subset of a kDrive public link that this client exposes.
type ShareInfo struct {
	ShareURL string `json:"url"`
}
