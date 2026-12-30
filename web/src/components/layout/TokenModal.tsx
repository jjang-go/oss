import { useEffect, useState } from "react";
import { Button } from "@/components/ui/button";
import { Dialog } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { t } from "@/lib/i18n";

interface TokenModalProps {
  open: boolean;
  lang: string;
  currentToken: string;
  onClose: () => void;
  onSave: (token: string) => void;
}

export function TokenModal({ open, lang, currentToken, onClose, onSave }: TokenModalProps) {
  const [value, setValue] = useState(currentToken);

  useEffect(() => {
    if (open) setValue(currentToken);
  }, [open, currentToken]);

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t(lang, "auth.title")}
      description={t(lang, "auth.description")}
    >
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault();
          onSave(value.trim());
        }}
      >
        <div className="space-y-1.5">
          <label className="text-[11px] font-medium text-[var(--fg-muted)]">
            {t(lang, "auth.token_label")}
          </label>
          <Input
            type="password"
            autoFocus
            placeholder={t(lang, "auth.token_placeholder")}
            value={value}
            onChange={(e) => setValue(e.target.value)}
          />
        </div>
        <div className="flex items-center justify-between gap-2 pt-1">
          {currentToken ? (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              onClick={() => onSave("")}
            >
              {t(lang, "auth.clear")}
            </Button>
          ) : (
            <span />
          )}
          <div className="flex items-center gap-2">
            <Button type="button" variant="outline" onClick={onClose}>
              {t(lang, "common.cancel")}
            </Button>
            <Button type="submit">{t(lang, "auth.connect")}</Button>
          </div>
        </div>
      </form>
    </Dialog>
  );
}
