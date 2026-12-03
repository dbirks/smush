import type { NodeType } from "@smush/runtime";
import type {
  ButtonProps,
  DividerProps,
  EmptyStateProps,
  HostComponent,
  IconProps,
  ImageProps,
  ListProps,
  ModalProps,
  NavigationLinkProps,
  PickerProps,
  ProgressProps,
  ScreenProps,
  ScrollViewProps,
  SliderProps,
  SpacerProps,
  StackProps,
  TextInputProps,
  TextProps,
  ToggleProps,
} from "./types.js";

/** Create a typed string-tag host component recognized directly by the Smush reconciler. */
function hostComponent<P>(tag: NodeType): HostComponent<P> {
  return tag as unknown as HostComponent<P>;
}

export const Screen = hostComponent<ScreenProps>("Screen");
export const VStack = hostComponent<StackProps>("VStack");
export const HStack = hostComponent<StackProps>("HStack");
export const ZStack = hostComponent<StackProps>("ZStack");
export const ScrollView = hostComponent<ScrollViewProps>("ScrollView");
export const Text = hostComponent<TextProps>("Text");
export const Button = hostComponent<ButtonProps>("Button");
export const Icon = hostComponent<IconProps>("Icon");
export const Image = hostComponent<ImageProps>("Image");
export const List = hostComponent<ListProps>("List");
export const Divider = hostComponent<DividerProps>("Divider");
export const Spacer = hostComponent<SpacerProps>("Spacer");
export const TextInput = hostComponent<TextInputProps>("TextInput");
export const Toggle = hostComponent<ToggleProps>("Toggle");
export const Picker = hostComponent<PickerProps>("Picker");
export const Slider = hostComponent<SliderProps>("Slider");
export const Progress = hostComponent<ProgressProps>("Progress");
export const NavigationLink = hostComponent<NavigationLinkProps>("NavigationLink");
export const Modal = hostComponent<ModalProps>("Modal");
export const EmptyState = hostComponent<EmptyStateProps>("EmptyState");
