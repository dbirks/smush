import type { ReactNode } from "react";
import type { NodeType } from "@smush/runtime";

export type ColorToken =
  | "primary"
  | "secondary"
  | "accent"
  | "danger"
  | "success"
  | "warning"
  | "muted"
  | "background"
  | "surface"
  | "text"
  | "textSecondary"
  | `#${string}`;

export type FontSizeToken = "caption" | "footnote" | "body" | "headline" | "title" | "largeTitle";
export type FontWeightToken = "regular" | "medium" | "semibold" | "bold";
export type TextAlignToken = "leading" | "center" | "trailing";
export type AlignToken = "leading" | "center" | "trailing" | "stretch";

export interface UiStyle {
  color?: ColorToken;
  background?: ColorToken;
  padding?: number;
  paddingH?: number;
  paddingV?: number;
  cornerRadius?: number;
  fontSize?: FontSizeToken;
  fontWeight?: FontWeightToken;
  textAlign?: TextAlignToken;
  flex?: number;
  align?: AlignToken;
  opacity?: number;
}

export interface CommonProps {
  accessibilityLabel?: string;
  accessibilityHint?: string;
  testId?: string;
  hidden?: boolean;
  style?: UiStyle;
  children?: ReactNode;
}

export interface ScreenProps extends CommonProps {
  title?: string;
}

export interface StackProps extends CommonProps {
  spacing?: number;
  alignment?: "leading" | "center" | "trailing" | "top" | "bottom" | "stretch";
}

export interface ScrollViewProps extends CommonProps {
  axis?: "vertical" | "horizontal";
}

export interface TextProps extends CommonProps {
  text?: string;
  lineLimit?: number;
}

export type ButtonRole = "default" | "primary" | "destructive" | "cancel";

export interface ButtonProps extends CommonProps {
  label?: string;
  icon?: string;
  role?: ButtonRole;
  disabled?: boolean;
  onPress?: () => void;
}

export type IconName =
  | "mic"
  | "check"
  | "close"
  | "plus"
  | "minus"
  | "trash"
  | "gear"
  | "back"
  | "forward"
  | "home"
  | "list"
  | "star"
  | "heart"
  | "info"
  | "warning"
  | "error"
  | "refresh"
  | "send"
  | "search"
  | "play"
  | "pause"
  | "stop"
  | "cloud"
  | "cloud-off"
  | "lock"
  | "unlock"
  | "user"
  | "bolt"
  | "clock";

export interface IconProps extends CommonProps {
  name: IconName;
  size?: number;
}

export interface ImageProps extends CommonProps {
  asset: string;
  width?: number;
  height?: number;
  fit?: "contain" | "cover";
}

export interface ListProps extends CommonProps {
  onEndReached?: () => void;
}

export type DividerProps = CommonProps;
export type SpacerProps = CommonProps;

export interface TextInputProps extends CommonProps {
  value?: string;
  placeholder?: string;
  multiline?: boolean;
  maxLength?: number;
  dictation?: boolean;
  onChange?: (payload?: { value?: string }) => void;
  onSubmit?: (payload?: { value?: string }) => void;
}

export interface ToggleProps extends CommonProps {
  label?: string;
  value: boolean;
  disabled?: boolean;
  onToggle?: (payload?: { value?: boolean }) => void;
}

export interface PickerOption {
  value: string;
  label: string;
}

export interface PickerProps extends CommonProps {
  label?: string;
  value?: string;
  options: readonly PickerOption[];
  onChange?: (payload?: { value?: string }) => void;
}

export interface SliderProps extends CommonProps {
  value: number;
  min?: number;
  max?: number;
  step?: number;
  label?: string;
  onChange?: (payload?: { value?: number }) => void;
}

export interface ProgressProps extends CommonProps {
  value?: number;
  label?: string;
}

export interface NavigationLinkProps extends CommonProps {
  label: string;
  onPress?: () => void;
}

export interface ModalProps extends CommonProps {
  open: boolean;
  title?: string;
  onDismiss?: () => void;
}

export interface EmptyStateProps extends CommonProps {
  title: string;
  message?: string;
  icon?: string;
}

export type HostComponent<P> = (props: P) => ReactNode;

export interface TextInstance {
  text: string;
}

export interface HostInstance {
  type: NodeType;
  props: Record<string, unknown>;
  children: InstanceChild[];
}

export type InstanceChild = HostInstance | TextInstance;
