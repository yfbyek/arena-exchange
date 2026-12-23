// Unit tests for lib/format.ts: display formatting is string work, so every case is a plain input → output.
// The one exception is fmtTime: its output also depends on the machine's timezone, so its block (at the bottom)
// either builds the input from local time or sets the timezone itself.
// lib/format.ts 的单元测试：显示格式化是纯字符串操作，每个用例都是简单的输入 → 输出。
// 唯一的例外是 fmtTime：它的输出还取决于机器的时区，所以它的测试块（在文件末尾）要么用本地时间构造输入，
// 要么自己设定时区。
import { afterEach, describe, expect, it, vi } from "vitest";
import { fmtPrice, fmtQty, fmtTime, formatDecimal, previewTotal, toUnits } from "./format";

describe("formatDecimal", () => {
  it("adds thousands separators and pads to dp", () => {
    expect(formatDecimal("9500.000000", 2)).toBe("9,500.00");
    expect(formatDecimal("0.5", 4)).toBe("0.5000");
    expect(formatDecimal("1234567", 2)).toBe("1,234,567.00");
  });

  it("truncates, never rounds (display only)", () => {
    // 0.999999 would round to 1.00; we show what you have, not more. 四舍五入会变成 1.00，这里只截断。
    expect(formatDecimal("0.999999", 2)).toBe("0.99");
    expect(formatDecimal("49999.995", 2)).toBe("49,999.99");
  });

  it("keeps big values exact because it never calls Number()", () => {
    // Above 2^53 a float would change the digits. 超过 2^53 浮点数会改掉数字。
    expect(formatDecimal("12345678901234567890.123456", 6)).toBe("12,345,678,901,234,567,890.123456");
    expect(formatDecimal("9007199254740993", 0)).toBe("9,007,199,254,740,993");
  });

  it("dp 0 drops the fraction", () => {
    expect(formatDecimal("1000.99", 0)).toBe("1,000");
  });

  it("does not crash on a sign or garbage (it formats, it does not validate)", () => {
    // The API never sends these; documenting today's behaviour so a change is noticed.
    // 接口不会发这些；这里记录现在的行为，以后行为变了能发现。
    expect(formatDecimal("-1234.5", 2)).toBe("-1,234.50");
    expect(formatDecimal("", 2)).toBe(".00");
  });
});

describe("fmtPrice / fmtQty", () => {
  it("use tick (2) and lot (4) precision", () => {
    expect(fmtPrice("50010.000000")).toBe("50,010.00");
    expect(fmtQty("0.12345678")).toBe("0.1234");
  });
});

describe("toUnits", () => {
  it("scales a decimal string to an integer of smallest units", () => {
    expect(toUnits("12.5", 6)).toBe(BigInt(12_500_000));
    expect(toUnits("0.0001", 8)).toBe(BigInt(10_000));
    expect(toUnits("1000000", 6)).toBe(BigInt("1000000000000"));
  });

  it("returns null for anything that is not a plain decimal", () => {
    for (const bad of ["", "-1", "+1", "1e5", "1,000", ".5", "5.", "abc", " 1"]) {
      expect(toUnits(bad, 6), bad).toBeNull();
    }
  });

  it("returns null when there are more decimals than the scale", () => {
    expect(toUnits("1.0000001", 6)).toBeNull();
  });
});

describe("previewTotal", () => {
  it("is ticks × lots, exact", () => {
    expect(previewTotal("50000.00", "0.0100")).toBe("500.000000");
    // A float would say 0.30000000000000004 for 0.1 + 0.2-like cases; BigInt is exact.
    // 浮点数会算出 0.30000000000000004 这类结果；BigInt 是精确的。
    expect(previewTotal("0.10", "3.0000")).toBe("0.300000");
  });

  it("handles the largest order without overflow", () => {
    // 1,000,000 × 100 = 100,000,000 USDT: far beyond 2^53 micro-USDT, still exact.
    // 1,000,000 × 100 = 1 亿 USDT：换成 micro-USDT 远超 2^53，仍然精确。
    expect(previewTotal("1000000.00", "100.0000")).toBe("100000000.000000");
  });

  it("pads tiny results", () => {
    expect(previewTotal("0.01", "0.0001")).toBe("0.000001");
  });

  it("shows — for invalid input", () => {
    expect(previewTotal("abc", "1")).toBe("—");
    expect(previewTotal("-5", "1")).toBe("—");
    expect(previewTotal("50000", "")).toBe("—");
  });
});

describe("fmtTime", () => {
  // fmtTime shows the viewer's LOCAL time, so "…T12:01:03Z" → "12:01:03" is only true on a UTC machine.
  // A test that hardcodes that pair fails on a laptop in Kathmandu (+05:45). Two blocks below avoid this:
  // the first works in whatever timezone the machine has, the second sets the timezone itself.
  // fmtTime 显示的是用户的本地时间，所以 "…T12:01:03Z" → "12:01:03" 只在 UTC 机器上成立，
  // 写死这一对值的测试在加德满都（+05:45）的电脑上会失败。下面两个测试块避开这个问题：
  // 第一个在机器的任何时区下都成立，第二个自己设定时区。

  describe("in this machine's own timezone", () => {
    // Build the input from LOCAL parts: new Date(2026, 11, 21, h, mi, s) means "h:mi:s on this machine's
    // clock" (month 11 is December), and toISOString() turns it into the UTC string the API would send.
    // fmtTime must show the same h:mi:s again, whatever the offset is. The date is fixed (not "today") so
    // the test does not depend on when it runs; no timezone changes its clocks on 21 Dec 2026, so every
    // local time in the table exists exactly once.
    // 用本地时间的各部分构造输入：new Date(2026, 11, 21, h, mi, s) 表示「这台机器的时钟上的 h:mi:s」
    // （月份 11 是十二月），toISOString() 把它变成接口会发的 UTC 字符串。不管时差是多少，fmtTime 都应该
    // 再显示出同样的 h:mi:s。日期是固定的（不是「今天」），测试结果不取决于哪天运行；2026-12-21 这天
    // 没有任何时区调钟，所以表里的每个本地时间都恰好存在一次。
    const localIso = (h: number, mi: number, s: number) => new Date(2026, 11, 21, h, mi, s).toISOString();

    it.each([
      { name: "afternoon is 24-hour, no am/pm", h: 15, mi: 4, s: 5, want: "15:04:05" },
      { name: "1 pm is 13", h: 13, mi: 0, s: 0, want: "13:00:00" },
      { name: "1 am is 01, so it cannot be mixed up with 1 pm", h: 1, mi: 2, s: 3, want: "01:02:03" },
      { name: "last second of the day", h: 23, mi: 59, s: 59, want: "23:59:59" },
      { name: "single digits are zero-padded", h: 9, mi: 8, s: 7, want: "09:08:07" },
      { name: "noon is 12", h: 12, mi: 0, s: 0, want: "12:00:00" },
      { name: "midnight is 00, not 24", h: 0, mi: 0, s: 0, want: "00:00:00" },
      { name: "one second after midnight", h: 0, mi: 0, s: 1, want: "00:00:01" },
    ])("local $want: $name", ({ h, mi, s, want }) => {
      // localIso() is called here, inside the test, so the input is built in the same timezone it is shown in.
      // localIso() 在测试内部调用，保证构造输入和显示输出用的是同一个时区。
      expect(fmtTime(localIso(h, mi, s))).toBe(want);
    });

    // About 1,200 fixed moments spread over 2026, one every 7 h 13 min 17 s. The odd step makes them land on
    // every hour of the day and on both sides of a summer-time (DST) change, in any timezone.
    // 2026 年里大约 1200 个固定时刻，每隔 7 小时 13 分 17 秒取一个。步长故意不取整，这样在任何时区里都能
    // 覆盖一天中的每个小时，以及夏令时切换的前后两边。
    const momentsIn2026 = (): Date[] => {
      const step = (7 * 3600 + 13 * 60 + 17) * 1000;
      const out: Date[] = [];
      for (let t = Date.UTC(2026, 0, 1); t < Date.UTC(2027, 0, 1); t += step) out.push(new Date(t));
      return out;
    };

    it("always has the shape HH:MM:SS with hours 00–23, all year round", () => {
      for (const d of momentsIn2026()) {
        expect(fmtTime(d.toISOString()), d.toISOString()).toMatch(/^([01]\d|2[0-3]):[0-5]\d:[0-5]\d$/);
      }
    });

    it("equals the Date's own local hour, minute and second, all year round", () => {
      // The expected text comes from getHours/getMinutes/getSeconds plus our own zero-padding, not from
      // toLocaleTimeString (that is what fmtTime calls; comparing it with itself would prove nothing).
      // 期望值用 getHours/getMinutes/getSeconds 加上我们自己的补零得到，不用 toLocaleTimeString
      // （fmtTime 内部就是调它；拿它和自己比什么也证明不了）。
      const pad2 = (n: number) => String(n).padStart(2, "0");
      for (const d of momentsIn2026()) {
        const want = `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
        expect(fmtTime(d.toISOString()), d.toISOString()).toBe(want);
      }
    });
  });

  describe("in a timezone set by the test", () => {
    // On a UTC machine (most CI) local time and UTC are the same, so the block above cannot notice a bug
    // that shows UTC instead of local time. Here the test sets the TZ environment variable itself: Node
    // re-reads the timezone when process.env.TZ is assigned, and Vitest runs each test file in its own
    // child process (pool "forks", the default), so this works and cannot leak into other test files.
    // With the zone fixed, both the input and the expected output are plain literals.
    // 在 UTC 机器上（大多数 CI）本地时间就是 UTC，上面的测试块发现不了「显示成 UTC 而不是本地时间」的 bug。
    // 这里由测试自己设置 TZ 环境变量：给 process.env.TZ 赋值时 Node 会重新读取时区，而 Vitest 把每个测试文件
    // 放在独立的子进程里跑（默认的 "forks" 池），所以设置能生效，也不会影响别的测试文件。
    // 时区固定后，输入和期望输出都可以直接写成字面量。
    afterEach(() => {
      vi.unstubAllEnvs(); // put the original TZ back after every test 每个测试后恢复原来的 TZ
    });

    it("precondition: setting TZ really changes this process's timezone, and undoing it restores it", () => {
      // If someone switches Vitest to pool "threads", process.env.TZ stops working (worker threads get a
      // copy of the environment). This test then fails first and says why. The table rows below fail too,
      // but they only show two different times, which does not tell you the reason.
      // 如果有人把 Vitest 改成 "threads" 池，process.env.TZ 就不起作用了（worker 线程拿到的是环境变量的副本）。
      // 那时这个测试会先失败并说明原因。下面表格的各行也会失败，但它们只报出两个对不上的时间，看不出原因。
      const at = new Date("2026-12-21T12:01:03Z");
      const before = at.getTimezoneOffset();
      // getTimezoneOffset() is minutes BEHIND UTC, so +05:45 is -345. 返回的是「比 UTC 慢多少分钟」，+05:45 即 -345。
      vi.stubEnv("TZ", "Asia/Kathmandu");
      expect(at.getTimezoneOffset(), "TZ=Asia/Kathmandu did not take effect").toBe(-345);
      vi.stubEnv("TZ", "America/New_York");
      expect(at.getTimezoneOffset(), "TZ=America/New_York did not take effect").toBe(300);
      vi.unstubAllEnvs();
      expect(at.getTimezoneOffset(), "the original timezone was not restored").toBe(before);
    });

    const DEC = "2026-12-21T12:01:03Z"; // the example in fmtTime's doc comment fmtTime 文档注释里的例子
    const JUN = "2026-06-21T12:01:03Z"; // same clock time half a year earlier 半年前的同一时刻

    it.each([
      // Whole-hour, half-hour and quarter-hour offsets. 整点、半小时和 45 分钟的时差。
      { zone: "UTC", note: "+00:00, the doc example", iso: DEC, want: "12:01:03" },
      { zone: "Asia/Kolkata", note: "+05:30", iso: DEC, want: "17:31:03" },
      { zone: "Asia/Kathmandu", note: "+05:45", iso: DEC, want: "17:46:03" },
      { zone: "Pacific/Kiritimati", note: "+14:00, already tomorrow", iso: DEC, want: "02:01:03" },
      // The same zone shows a different hour in winter and summer (DST). 同一时区冬天和夏天差一小时（夏令时）。
      { zone: "America/New_York", note: "-05:00 in winter", iso: DEC, want: "07:01:03" },
      { zone: "America/New_York", note: "-04:00 in summer", iso: JUN, want: "08:01:03" },
      { zone: "Pacific/Auckland", note: "+13:00 in its summer", iso: DEC, want: "01:01:03" },
      { zone: "Pacific/Auckland", note: "+12:00 in its winter", iso: JUN, want: "00:01:03" },
      // 24-hour clock: 3 pm in New York is 15, not 3. 24 小时制：纽约下午 3 点显示 15，不是 3。
      { zone: "America/New_York", note: "afternoon", iso: "2026-12-21T20:04:05Z", want: "15:04:05" },
      // Local midnight is 00:00:00, never 24:00:00. 本地午夜是 00:00:00，不是 24:00:00。
      { zone: "Asia/Kathmandu", note: "local midnight", iso: "2026-12-20T18:15:00Z", want: "00:00:00" },
      { zone: "America/New_York", note: "local midnight", iso: "2026-12-21T05:00:00Z", want: "00:00:00" },
      // The clock change itself: on 8 Mar 2026 New York jumps from 01:59:59 to 03:00:00, and on 1 Nov 2026
      // it goes from 01:59:59 back to 01:00:00.
      // 调钟的那一刻：2026-03-08 纽约从 01:59:59 直接跳到 03:00:00；2026-11-01 从 01:59:59 退回 01:00:00。
      { zone: "America/New_York", note: "just before clocks go forward", iso: "2026-03-08T06:59:59Z", want: "01:59:59" },
      { zone: "America/New_York", note: "clocks go forward", iso: "2026-03-08T07:00:00Z", want: "03:00:00" },
      { zone: "America/New_York", note: "just before clocks go back", iso: "2026-11-01T05:59:59Z", want: "01:59:59" },
      { zone: "America/New_York", note: "clocks go back", iso: "2026-11-01T06:00:00Z", want: "01:00:00" },
    ])("$zone ($note): $iso → $want", ({ zone, iso, want }) => {
      vi.stubEnv("TZ", zone);
      expect(fmtTime(iso)).toBe(want);
    });
  });
});
