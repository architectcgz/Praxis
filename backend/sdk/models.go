package sdk

import "praxis/core"

// ModelCatalog 只读访问已冻结的目录，宿主仅投影公开选项，不向界面传输内部配置。
func (a *App) ModelCatalog() core.ModelCatalog { return *a.rt.Config.Catalog }

func (a *App) DefaultApprovalMode() core.ApprovalMode { return a.rt.Config.Settings.ApprovalMode }
