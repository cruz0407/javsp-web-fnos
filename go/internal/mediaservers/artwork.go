package mediaservers

import (
	"context"
	"errors"
	"net/http"
	"strconv"
)

// catalogTarget mirrors media._catalog_target: resolve a media-* film to its
// server and item URL base.
func (s *Service) catalogTarget(taskID string) (Server, string, error) {
	task := s.CatalogTask(taskID)
	if task == nil {
		return Server{}, "", errors.New("媒体库影片不存在或已取消绑定")
	}
	reference := task.Map("media_reference")
	if reference == nil {
		return Server{}, "", errors.New("媒体库影片不存在或已取消绑定")
	}
	serverID := reference.String("server_id")
	var found *Server
	for _, server := range s.store.ListMediaServers() {
		if server.ID == serverID {
			copy := server
			found = &copy
			break
		}
	}
	if found == nil {
		return Server{}, "", errors.New("媒体服务器不存在")
	}
	itemPath := "/Items/" + pythonQuote(reference.String("item_id"))
	return *found, itemPath, nil
}

// catalogImage mirrors media.catalog_image.
func (s *Service) catalogImage(ctx context.Context, taskID, kind string, index int, content []byte, deleteImage, thumbnail bool) ([]byte, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	server, itemPath, err := s.catalogTarget(taskID)
	if err != nil {
		return nil, "", err
	}
	role := "Backdrop"
	if kind == "cover" {
		role = "Primary"
	}
	imagePath := itemPath + "/Images/" + role
	hasContent := content != nil
	if !hasContent {
		imagePath += "/" + strconv.Itoa(index)
	}
	if deleteImage {
		if _, _, err := s.client.Do(ctx, server, http.MethodDelete, imagePath, nil, imageTimeout, nil, ""); err != nil {
			return nil, "", err
		}
		s.clearCatalogCache()
		return nil, "", nil
	}
	if hasContent {
		writePath := imagePath
		if index >= 0 {
			writePath += "/" + strconv.Itoa(index)
		}
		if _, _, err := s.client.Do(ctx, server, http.MethodPost, writePath, nil, imageWriteTime, content, "image/jpeg"); err != nil {
			return nil, "", err
		}
		s.clearCatalogCache()
		return nil, "", nil
	}
	var params []QueryPair
	if thumbnail && kind == "cover" {
		params = []QueryPair{{Key: "MaxWidth", Value: "360"}, {Key: "MaxHeight", Value: "540"}}
	} else {
		params = []QueryPair{{Key: "MaxWidth", Value: "1200"}}
	}
	data, header, err := s.client.Do(ctx, server, http.MethodGet, imagePath, params, imageTimeout, nil, "")
	if err != nil {
		return nil, "", err
	}
	mediaType := ""
	if header != nil {
		mediaType = header.Get("Content-Type")
	}
	return data, mediaType, nil
}

// Image implements artwork.MediaArtwork.
func (s *Service) Image(ctx context.Context, taskID, kind string, index int, thumbnail bool) ([]byte, string, error) {
	return s.catalogImage(ctx, taskID, kind, index, nil, false, thumbnail)
}

// WriteImage implements artwork.MediaArtwork (POST /Items/{id}/Images/{Role}/{index}).
func (s *Service) WriteImage(ctx context.Context, taskID, kind string, index int, content []byte) error {
	if content == nil {
		content = []byte{}
	}
	_, _, err := s.catalogImage(ctx, taskID, kind, index, content, false, false)
	return err
}

// DeleteImage implements artwork.MediaArtwork (DELETE /Items/{id}/Images/{Role}/{index}).
func (s *Service) DeleteImage(ctx context.Context, taskID, kind string, index int) error {
	_, _, err := s.catalogImage(ctx, taskID, kind, index, nil, true, false)
	return err
}
