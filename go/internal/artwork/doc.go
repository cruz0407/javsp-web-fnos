// Package artwork implements the Go port of javsp_web's cover, fanart, stills
// and preview surface (item 189 / phase A·B3): the 46 /api/tasks/{id}/...
// routes from cover_edit.py, fanart_edit.py, local_preview.py, local_stills.py,
// artwork.py, tasks.py artwork/metadata/copy/playback helpers, plus
// /api/ffmpeg/{settings,verify}, /api/library/{delete,repair} and the
// task_actions/library delete-repair chain.
//
// Every route handler is exposed through RegisterRoutes so the coordinator can
// wire it in front of the httpsrv 501 stubs. The package only depends on
// javsp-go/internal/imaging (A3), javsp-go/internal/httpsrv (A1 read types) and
// javsp-go/internal/tasks (A2 store interface); it never modifies them.
package artwork
