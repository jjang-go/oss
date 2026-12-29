import en from "@/locales/en.json";
import ko from "@/locales/ko.json";

// 새 언어를 추가할 때는 locales/<lang>.json을 만들고 catalogs에 한 줄 등록한다.
const catalogs: Record<string, Record<string, string>> = {
  en,
  ko,
};

export type LangCode = keyof typeof catalogs;

export const supportedLanguages: string[] = Object.keys(catalogs);

export function t(lang: string, key: string, vars?: Record<string, string | number>): string {
  const dict = catalogs[lang] ?? catalogs.en;
  let text = dict[key] ?? catalogs.en[key] ?? key;
  if (vars) {
    for (const [k, v] of Object.entries(vars)) {
      text = text.replaceAll(`{{${k}}}`, String(v));
    }
  }
  return text;
}
