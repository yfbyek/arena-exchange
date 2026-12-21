import type { ReactNode } from "react";
import styles from "./Panel.module.css";

/**
 * A titled box; every section of /trade is one. Also re-exports the shared class names.
 * 带标题的方框，交易页每个区块都是一个。同时导出共用的样式类名。
 */
export function Panel({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className={styles.panel}>
      <h2 className={styles.title}>{title}</h2>
      {children}
    </section>
  );
}

/** Shared CSS-module classes (row, num, bid, ask, error, muted, button). 共用的 CSS Module 类名。 */
export { styles as panelStyles };
