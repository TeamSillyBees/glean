import {
  useEffect,
  useRef,
  useState,
  type ReactNode,
  type FormEvent,
} from "react";
import { api, safeURL, type User } from "./data";
export function Modal({
  title,
  close,
  children,
}: {
  title: string;
  close: () => void;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const d = ref.current;
    d?.showModal();
    return () => d?.close();
  }, []);
  return (
    <dialog ref={ref} aria-label={title} onCancel={close}>
      <div className="dialog-title">
        <h2>{title}</h2>
        <button onClick={close} aria-label="关闭">
          ×
        </button>
      </div>
      {children}
    </dialog>
  );
}
export function External({
  url,
  children,
}: {
  url?: string;
  children: ReactNode;
}) {
  const href = safeURL(url);
  return href ? (
    <a href={href} target="_blank" rel="noreferrer">
      {children} ↗
    </a>
  ) : (
    <span>{children}</span>
  );
}
export function Login({
  close,
  success,
}: {
  close: () => void;
  success: (u: User) => void;
}) {
  const [error, setError] = useState(""),
    [busy, setBusy] = useState(false);
  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setBusy(true);
    const data = new FormData(e.currentTarget);
    try {
      const u = await api<User>("login", {
        name: data.get("name"),
        password: data.get("password"),
      });
      success(u);
    } catch (e) {
      setError(String((e as Error).message));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Modal title="登录 Glean" close={close}>
      <form onSubmit={submit}>
        <label>
          账号
          <input name="name" required autoComplete="username" autoFocus />
        </label>
        <label>
          密码
          <input
            type="password"
            name="password"
            required
            autoComplete="current-password"
          />
        </label>
        {error && <p role="alert">{error}</p>}
        <button className="primary" disabled={busy}>
          登录
        </button>
      </form>
    </Modal>
  );
}
