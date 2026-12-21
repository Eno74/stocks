import type { Session } from '../lib/session.ts';
import { Card } from './Card.tsx';

/** Shown instead of the page while the server has not named this device's account. */
export function AccessPanel({ session }: { session: Session }) {
  return (
    <Card as="article" className="access-card" title="접속 확인">
      {session.kind === 'checking' ? (
        <p role="status">접속을 확인하는 중입니다…</p>
      ) : session.kind === 'offline' ? (
        <p className="cache-error" role="alert">{session.message}</p>
      ) : (
        <p className="cache-error" role="alert">이 기기의 tailnet 계정은 이 서비스를 쓸 수 없습니다.</p>
      )}
    </Card>
  );
}
