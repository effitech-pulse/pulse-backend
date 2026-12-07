package bootstrap

import "context"

// OpenModelAlertTaskOperator использует существующий защищённый профиль без DATABASE_URL fallback.
func OpenModelAlertTaskOperator(ctx context.Context, path string) (*UAOperatorHandle, error) {
	return OpenUAOperator(ctx, path, false)
}
