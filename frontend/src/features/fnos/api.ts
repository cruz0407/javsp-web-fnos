import { request } from '../../api';
import type { BridgeConfig, BridgeSettings } from './model';

export const bridgeStatusPath = '/api/fnos-bridge/status';
export const bridgeHistoryPath = '/api/fnos-bridge/history';
export const bridgeLogsPath = '/api/fnos-bridge/logs?limit=200';

// The shared transport forwards the verb verbatim. Keep the PUT overload local to this feature.
const put = request as typeof request & ((path: string, options: { method: 'PUT'; data: { settings: BridgeSettings } }) => Promise<BridgeConfig>);

export function saveBridgeSettings(settings: BridgeSettings): Promise<BridgeConfig> {
  return put('/api/fnos-bridge/config', { method: 'PUT', data: { settings } });
}
