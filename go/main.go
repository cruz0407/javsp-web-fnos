// Command javsp-go is the Go web/orchestration layer (plan §4). Wiring is done
// by the coordinator at integration; workstreams register routes via their own
// RegisterRoutes(mux, deps) once deps interfaces are finalized.
package main

func main() {
	// TODO(coordinator): wire httpsrv(A1) + tasks/storage(A2) + fnos/image(A3)
	// + sidecar/discovery(A4) once workstreams land. Placeholder keeps module buildable.
}