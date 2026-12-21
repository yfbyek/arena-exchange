import styles from "./Banner.module.css";

/**
 * The always-visible "Demo — no real funds" warning (PRD §5, TECH-SPEC §10). No props, no state, on
 * purpose: nothing can hide it.
 * 一直显示的「演示 — 非真实资金」提示（PRD §5，TECH-SPEC §10）。故意没有参数和状态：什么都不能把它藏起来。
 */
export function Banner() {
  return (
    <div className={styles.banner} role="note">
      ⚠ DEMO — NO REAL FUNDS · 演示 — 非真实资金
    </div>
  );
}
