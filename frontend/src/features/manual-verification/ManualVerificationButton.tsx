import { useEffect } from 'react';
import { ShieldAlert } from 'lucide-react';
import { useAdminSession, useManualSessions } from './hooks';
import { firstActionable, firstViewable, sessionNeedsInteraction } from './model';
import { openManualVerification, registerManualScopeLabel, selectManualSession } from './store';

/**
 * Inline entry for discovery (route C) and scraped tasks (route D).
 * Pass the task/source id as `scope`; pass the operation name as `label`.
 * Renders nothing for non-admins or when no session belongs to the scope.
 */
export function ManualVerificationButton({ scope, label, className }: {
  scope?: string;
  label?: string;
  className?: string;
}) {
  const isAdmin = useAdminSession();
  const { data: sessions = [] } = useManualSessions(isAdmin, false);
  useEffect(() => {
    if (scope && label) registerManualScopeLabel(scope, label);
  }, [scope, label]);
  const matches = scope ? sessions.filter(session => session.scope === scope) : sessions;
  const now = Date.now();
  const target = firstActionable(matches, now) ?? firstViewable(matches, now) ?? matches[0];
  if (!isAdmin || !target) return null;
  const waiting = sessionNeedsInteraction(target, now);
  return <button type="button" className={className ? `button manual-verification-entry ${className}` : 'button manual-verification-entry'}
    onClick={() => { selectManualSession(target.id); openManualVerification(target.id); }}>
    <ShieldAlert size={16} aria-hidden />
    {label ?? '人工验证'}
    <span>{waiting ? '等待手动操作' : '查看进度'}</span>
  </button>;
}