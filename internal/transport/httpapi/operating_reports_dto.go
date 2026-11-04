package httpapi

// operatingProblemDTO не раскрывает SQL, source identities или скрытые ссылки.
type operatingProblemDTO struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
