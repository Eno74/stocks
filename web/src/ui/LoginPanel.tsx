import { LOGIN_PATH } from '../lib/api.ts';
import type { Session } from '../lib/session.ts';
import { Card } from './Card.tsx';

/** Shown instead of the page while nobody is signed in. */
export function LoginPanel({ session }: { session: Session }) {
  const message = session.kind === 'signedOut' || session.kind === 'offline' ? session.message : null;

  return (
    <Card as="article" className="login-card" title="로그인">
      {session.kind === 'checking' ? (
        <p role="status">로그인 상태를 확인하는 중입니다…</p>
      ) : (
        <>
          <p>허용된 Google 계정으로 로그인하면 관심종목과 시장 자료를 불러옵니다.</p>
          {message !== null && <p className="cache-error" role="alert">{message}</p>}
          <div className="actions">
            <a className="pill pill-primary" href={LOGIN_PATH}>Google 계정으로 로그인</a>
          </div>
        </>
      )}
    </Card>
  );
}
