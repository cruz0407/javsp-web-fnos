package verif

import (
	"net/http"
)

// SakuraOfflineDetail is the owner-decided retirement message for the Sakura
// plugin host/market (plan §8 decision 3: 下线). The seven /api/sakura/* routes
// stay in the frozen route table so auth and path contracts are unchanged, but
// they answer 410 Gone with an explicit Chinese "已下线" detail instead of the
// 501 stub ("有用功能已直接内置系统").
const SakuraOfflineDetail = "Sakura 插件功能已下线"

// sakuraOfflineHandler answers every /api/sakura/* route.
func (s *Service) sakuraOfflineHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-JavSP-Retired", "sakura")
	writeDetail(w, http.StatusGone, SakuraOfflineDetail)
}
