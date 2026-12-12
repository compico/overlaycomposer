package twitch

import (
	"context"
	"net/http"
	"net/url"
)

const (
	badgesPath       = "/helix/chat/badges"
	globalBadgesPath = "/helix/chat/badges/global"
)

// BadgeVersion — одна версия значка чата (у подписчика версия — месяцы).
type BadgeVersion struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	ImageURL string `json:"image_url_4x"`
	Image2x  string `json:"image_url_2x"`
	Image1x  string `json:"image_url_1x"`
}

// BadgeSet — набор значков.
type BadgeSet struct {
	ID       string         `json:"set_id"`
	Versions []BadgeVersion `json:"versions"`
}

// ChatBadges возвращает значки чата: broadcasterID "" — глобальные, иначе значки канала (подписчик, бит-значки). Нужен подключённый
// аккаунт стримера (права не нужны). У версий ImageURL — самая крупная из картинок, какая есть.
func (m *Manager) ChatBadges(ctx context.Context, broadcasterID string) ([]BadgeSet, error) {
	path, q := globalBadgesPath, url.Values(nil)
	if broadcasterID != "" {
		path, q = badgesPath, url.Values{"broadcaster_id": {broadcasterID}}
	}
	var out struct {
		Data []BadgeSet `json:"data"`
	}
	if err := m.helixWith(ctx, nil, http.MethodGet, path, q, nil, &out); err != nil {
		return nil, err
	}
	for i := range out.Data {
		for j := range out.Data[i].Versions {
			v := &out.Data[i].Versions[j]
			if v.ImageURL == "" {
				v.ImageURL = v.Image2x
			}
			if v.ImageURL == "" {
				v.ImageURL = v.Image1x
			}
		}
	}
	return out.Data, nil
}
