import type { InputHTMLAttributes, ReactNode } from 'react';
import { Button } from '@ui-sdk/react/button';
import {
  Dialog,
  DialogBackdrop,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@ui-sdk/react/dialog';
import {
  SegmentedControl,
  SegmentedControlIndicator,
  SegmentedControlItem,
} from '@ui-sdk/react/segmented-control';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectItemIndicator,
  SelectItemText,
  SelectTrigger,
  SelectValue,
} from '@ui-sdk/react/select';
import { Switch, SwitchThumb } from '@ui-sdk/react/switch';
import { Tabs, TabsList, TabsPanel, TabsTab } from '@ui-sdk/react/tabs';
import {
  Toast,
  ToastClose,
  ToastDescription,
  ToastRegion,
  ToastTitle,
  toast,
} from '@ui-sdk/react/toast';
import { Check, ChevronDown, Loader2, X } from 'lucide-react';

export { toast };

/* ==========================================================================
   Brand mark: two coupled hooks, one lit signal point.
   ========================================================================== */
export function UULogo({ size = 28 }: { size?: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 32 32"
      fill="none"
      aria-hidden="true"
      className="uu-brand-mark"
    >
      <path
        d="M6.5 7.5v9a7 7 0 0 0 7 7h2.25"
        stroke="currentColor"
        strokeWidth="2.1"
        strokeLinecap="round"
      />
      <path
        d="M25.5 24.5v-9a7 7 0 0 0-7-7H16.25"
        stroke="var(--uu-accent)"
        strokeWidth="2.1"
        strokeLinecap="round"
      />
      <circle cx="6.5" cy="6.25" r="2.2" fill="var(--uu-accent)" />
      <circle cx="25.5" cy="25.75" r="2.2" fill="currentColor" />
      <path
        d="M13.25 16h5.5"
        stroke="var(--uu-accent)"
        strokeWidth="2.1"
        strokeLinecap="round"
      />
    </svg>
  );
}

/* ==========================================================================
   Buttons
   ========================================================================== */
type ButtonVariant = 'primary' | 'secondary' | 'ghost' | 'danger' | 'outline';
type ButtonSize = 'sm' | 'md' | 'lg';

interface UUButtonProps {
  variant?: ButtonVariant;
  size?: ButtonSize;
  loading?: boolean;
  disabled?: boolean;
  className?: string;
  title?: string;
  type?: 'button' | 'submit' | 'reset';
  onClick?: () => void | Promise<unknown>;
  children: ReactNode;
}

export function UUButton({
  variant = 'secondary',
  size = 'md',
  loading = false,
  disabled = false,
  className = '',
  title,
  type = 'button',
  onClick,
  children,
}: UUButtonProps) {
  return (
    <Button
      type={type}
      disabled={disabled || loading}
      title={title}
      onClick={onClick ? () => onClick() : undefined}
      className={`uu-button uu-button-${variant} uu-button-${size} ${className}`}
    >
      {loading && <Loader2 className="w-3.5 h-3.5 animate-spin shrink-0" />}
      {children}
    </Button>
  );
}

/* ==========================================================================
   Inputs
   ========================================================================== */
export function UUInput({
  className = '',
  ...props
}: InputHTMLAttributes<HTMLInputElement>) {
  return (
    <input
      {...props}
      className={`w-full h-[38px] px-3 rounded-[8px] bg-[var(--uu-surface)] border border-[var(--uu-border-strong)] text-[14px] text-[var(--uu-text)] placeholder:text-[var(--uu-text-muted)] focus:outline-none focus:border-[var(--uu-accent)] focus:ring-[3px] focus:ring-[var(--uu-accent-soft)] transition-[border-color,box-shadow] duration-150 disabled:opacity-50 ${className}`}
    />
  );
}

/* ==========================================================================
   Switch
   ========================================================================== */
export function UUSwitch({
  checked,
  onCheckedChange,
  disabled,
  ariaLabel,
}: {
  checked: boolean;
  onCheckedChange: (checked: boolean) => void;
  disabled?: boolean;
  ariaLabel?: string;
}) {
  return (
    <Switch
      checked={checked}
      onCheckedChange={(next) => onCheckedChange(next)}
      disabled={disabled}
      aria-label={ariaLabel}
      className="uu-switch"
    >
      <SwitchThumb className="uu-switch-thumb" />
    </Switch>
  );
}

/* ==========================================================================
   Select
   ========================================================================== */
export interface SelectOption<T extends string = string> {
  value: T;
  label: string;
  description?: string;
}

export function UUSelect<T extends string = string>({
  value,
  onValueChange,
  options,
  placeholder = '请选择',
  disabled = false,
  ariaLabel,
}: {
  value: T;
  onValueChange: (val: T) => void;
  options: SelectOption<T>[];
  placeholder?: string;
  disabled?: boolean;
  ariaLabel?: string;
}) {
  const selectedLabel = options.find((opt) => opt.value === value)?.label;
  return (
    <Select<T>
      value={value}
      disabled={disabled}
      onValueChange={(next) => {
        if (next !== null) {
          onValueChange(next);
        }
      }}
    >
      <SelectTrigger className="uu-select-trigger" aria-label={ariaLabel}>
        <SelectValue placeholder={placeholder} className="truncate text-left">
          {selectedLabel ?? placeholder}
        </SelectValue>
        <ChevronDown className="w-4 h-4 text-[var(--uu-text-muted)] shrink-0" />
      </SelectTrigger>
      <SelectContent className="uu-select-content" sideOffset={6}>
        {options.map((opt) => (
          <SelectItem key={opt.value} value={opt.value} className="uu-select-item">
            <div className="flex flex-col text-left">
              <SelectItemText>{opt.label}</SelectItemText>
              {opt.description && (
                <span className="text-[13px] text-[var(--uu-text-muted)] font-normal">
                  {opt.description}
                </span>
              )}
            </div>
            <SelectItemIndicator>
              <Check className="w-3.5 h-3.5 text-[var(--uu-accent-text)] shrink-0" />
            </SelectItemIndicator>
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}

/* ==========================================================================
   Segmented control
   ========================================================================== */
export function UUSegmented<T extends string = string>({
  value,
  onValueChange,
  options,
  className = '',
}: {
  value: T;
  onValueChange: (val: T) => void;
  options: { value: T; label: string }[];
  className?: string;
}) {
  return (
    <SegmentedControl<T>
      value={value}
      onValueChange={(next) => {
        if (next) onValueChange(next);
      }}
      className={`uu-segmented ${className}`}
    >
      <SegmentedControlIndicator className="uu-segmented-indicator" />
      {options.map((opt) => (
        <SegmentedControlItem
          key={opt.value}
          value={opt.value}
          className="uu-segmented-item"
        >
          {opt.label}
        </SegmentedControlItem>
      ))}
    </SegmentedControl>
  );
}

/* ==========================================================================
   Dialog
   ========================================================================== */
export function UUDialog({
  open,
  onOpenChange,
  title,
  description,
  children,
  widthClass = '',
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description?: string;
  children: ReactNode;
  widthClass?: string;
}) {
  return (
    <Dialog open={open} onOpenChange={(next) => onOpenChange(next)}>
      <DialogBackdrop className="uu-dialog-backdrop" />
      <DialogContent className={`uu-dialog-content ${widthClass}`}>
        <div className="flex items-start justify-between gap-4 mb-5">
          <div>
            <DialogTitle className="uu-dialog-title m-0">{title}</DialogTitle>
            {description && (
              <DialogDescription className="uu-dialog-description mb-0">
                {description}
              </DialogDescription>
            )}
          </div>
          <DialogClose aria-label="关闭弹窗" className="uu-dialog-close">
            <X className="w-4 h-4" />
          </DialogClose>
        </div>
        {children}
      </DialogContent>
    </Dialog>
  );
}

/* ==========================================================================
   Tabs
   ========================================================================== */
export function UUTabs<T extends string = string>({
  value,
  onValueChange,
  tabs,
  children,
}: {
  value: T;
  onValueChange: (val: T) => void;
  tabs: { value: T; label: string; icon?: ReactNode }[];
  children: ReactNode;
}) {
  return (
    <Tabs<T>
      value={value}
      onValueChange={(next) => {
        if (next) onValueChange(next);
      }}
    >
      <TabsList className="uu-tabs-list mb-4">
        {tabs.map((tab) => (
          <TabsTab key={tab.value} value={tab.value} className="uu-tabs-tab">
            {tab.icon}
            {tab.label}
          </TabsTab>
        ))}
      </TabsList>
      {children}
    </Tabs>
  );
}

export { TabsPanel as UUTabsPanel };

/* ==========================================================================
   Toast host
   ========================================================================== */
export function UUToastHost() {
  return (
    <ToastRegion side="bottom" align="end" maxVisible={4} className="uu-toast-region">
      {(t) => (
        <Toast key={t.id} className="uu-toast-item">
          <div className="min-w-0 flex-1">
            <ToastTitle className="text-[13px] font-semibold text-[var(--uu-text)]" />
            <ToastDescription className="text-[13px] text-[var(--uu-text-secondary)] mt-0.5 break-words" />
          </div>
          <ToastClose
            aria-label="关闭通知"
            className="w-6 h-6 rounded-[4px] inline-flex items-center justify-center text-[var(--uu-text-muted)] hover:text-[var(--uu-text)] hover:bg-[var(--uu-surface-hover)] bg-transparent border-0 cursor-pointer shrink-0"
          >
            <X className="w-3.5 h-3.5" />
          </ToastClose>
        </Toast>
      )}
    </ToastRegion>
  );
}
