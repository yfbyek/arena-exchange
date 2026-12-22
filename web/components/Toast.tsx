"use client";

import { createContext, useCallback, useContext, useRef, useState, type ReactNode } from "react";
import styles from "./Toast.module.css";

/** success = green, error = red. 成功是绿色，错误是红色。 */
export type ToastKind = "success" | "error";

interface ToastItem {
  id: number;
  kind: ToastKind;
  text: string;
}

/** How long a toast stays: errors longer, they carry a code and request id to read. 显示时长：错误更久，要看错误码和 request id。 */
const TTL_MS: Record<ToastKind, number> = { success: 3500, error: 8000 };

// The context holds only the `toast()` function; the list itself stays inside ToastProvider, so showing
// a toast re-renders the toast stack, not the components that call toast().
// context 里只放 `toast()` 函数，列表本身留在 ToastProvider 里，所以弹出提示只重新渲染提示栏，不会让调用 toast() 的组件重新渲染。
const ToastContext = createContext<(kind: ToastKind, text: string) => void>(() => {});

/**
 * A tiny toast system (no UI library, TECH-SPEC §10): wrap a page in <ToastProvider>, then any child calls
 * `const toast = useToast(); toast("success", "Order placed")`. The stack is one polite live region, so
 * screen readers announce each new message without interrupting.
 * 一个很小的提示系统（不用 UI 库，TECH-SPEC §10）：用 <ToastProvider> 包住页面，子组件里
 * `const toast = useToast(); toast("success", "Order placed")` 即可。提示栏是一个 polite 的 live region，
 * 读屏软件会在不打断用户的情况下读出每条新消息。
 */
export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<ToastItem[]>([]);
  const nextId = useRef(1); // a counter that must not trigger renders 计数器，变了也不需要重新渲染

  const dismiss = useCallback((id: number) => setItems((xs) => xs.filter((x) => x.id !== id)), []);

  // useCallback: the same function on every render, so components using it don't see a "new" value.
  // useCallback：每次渲染都是同一个函数，用到它的组件不会拿到「新」值。
  const toast = useCallback(
    (kind: ToastKind, text: string) => {
      const id = nextId.current++;
      setItems((xs) => [...xs.slice(-3), { id, kind, text }]); // at most 4 on screen 最多同时 4 条
      setTimeout(() => dismiss(id), TTL_MS[kind]);
    },
    [dismiss],
  );

  return (
    <ToastContext value={toast}>
      {children}
      {/* Always rendered (even empty): a live region must exist BEFORE text is added to be announced.
          一直渲染（哪怕是空的）：live region 必须在文字加进来之前就存在，读屏软件才会读出。 */}
      <div className={styles.stack} role="status" aria-live="polite">
        {items.map((t) => (
          <div key={t.id} className={`${styles.toast} ${t.kind === "error" ? styles.error : styles.success}`}>
            <span className={styles.text}>{t.text}</span>
            <button type="button" className={styles.close} aria-label="Dismiss" onClick={() => dismiss(t.id)}>
              ×
            </button>
          </div>
        ))}
      </div>
    </ToastContext>
  );
}

/** Get the `toast(kind, text)` function from the nearest <ToastProvider>. 取最近的 <ToastProvider> 提供的 toast 函数。 */
export const useToast = () => useContext(ToastContext);
