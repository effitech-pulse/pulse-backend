package domain

// DevLiveConnectorBinding ограничивает разовую подготовку checkpoint точным профилем.
type DevLiveConnectorBinding struct {
	SourceID       string
	ProfileVersion int
}
