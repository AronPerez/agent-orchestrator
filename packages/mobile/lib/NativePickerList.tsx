import { FieldGroup, ListItem } from "@expo/ui";
import { ListItem as ComposeListItem, RadioButton, RNHostView, Surface, Text as ComposeText } from "@expo/ui/jetpack-compose";
import { alpha, fillMaxWidth, selectable } from "@expo/ui/jetpack-compose/modifiers";
import { ProgressView, Text as SwiftUIText, VStack } from "@expo/ui/swift-ui";
import { accessibilityAddTraits, accessibilityLabel, disabled as disabledModifier, font, foregroundStyle, listRowBackground, listRowInsets, listRowSeparator, listSectionSpacing, refreshable, scrollContentBackground } from "@expo/ui/swift-ui/modifiers";
import { type ReactElement, type ReactNode } from "react";
import { FlatList, Platform, RefreshControl, StyleSheet, Text, View } from "react-native";
import { AppSymbol } from "./AppSymbol";
import { keyboardClearance } from "./keyboardClearance";
import { refreshControlColors } from "./refreshControlColors";
import { Spinner } from "./Spinner";
import { appFont } from "./swiftUIFont";
import { secondaryForeground } from "./swiftUIStyles";
import type { Theme } from "./theme";
import { useTheme, useThemedStyles, useThemeState } from "./ThemeProvider";
import { iconSize, sheetInset, space, stateOpacity, type } from "./tokens";
import { SheetHeader } from "./ui";
import { useAnnounceAlerts } from "./useAnnounceAlerts";
import { InlineHost, ScreenHost } from "./native-host";

export type PickerOption = {
	id: string;
	title: string;
	/** A second line under the title. */
	detail?: string;
	/** Draws the detail in amber: something the user can act on. */
	warn?: boolean;
	/** Shown, with its detail, but not choosable. */
	disabled?: boolean;
	/** A React Native mark beside the title, such as an agent's logo. */
	mark?: ReactElement;
	/** Titles the group this option starts or continues; consecutive options sharing it are one group. */
	section?: string;
};

/** Something that went wrong, said above the rows. */
export type PickerAlert = { text: string; tone: "warning" | "error" };

/** Consecutive options with the same `section`, in order. */
export function pickerSections(options: readonly PickerOption[]): { title?: string; options: PickerOption[] }[] {
	const sections: { title?: string; options: PickerOption[] }[] = [];
	for (const option of options) {
		const last = sections.at(-1);
		if (last && last.title === option.section) last.options.push(option);
		else sections.push({ title: option.section, options: [option] });
	}
	return sections;
}

// The notes stand close to the rows they are about, in line with their text.
const noteInsets = { top: 0, leading: space.xl, bottom: space.sm, trailing: space.xl };
const footnote = (color: string) => [appFont("footnote"), foregroundStyle(color)];

/**
 * A single choice in a sheet, as each platform draws one: on iOS a Form whose
 * current row carries a checkmark, on Android Material list items led by a
 * radio button. Pull down on either to refresh.
 *
 * `hint`, `alerts`, `loading` and `note` stand above the rows. iOS lays the
 * sheet's bar over anything put above the Form, so there they are its first
 * section. `footer` follows the rows and is native: SwiftUI
 * `FieldGroup.Section`s on iOS, a React Native element (holding its own Compose
 * host) on Android.
 */
export function NativePickerList({ title, hint, alerts = [], loading, search, note, options, selected, onSelect, refreshing, onRefresh, empty, footer }: {
	/** Android's, in the body; iOS titles the sheet in its native bar. */
	title: string;
	/** What the choice is for. */
	hint?: string;
	alerts?: readonly PickerAlert[];
	/** Names what is still being read, beside a spinner. */
	loading?: string;
	/** A `ComposerSearchField`, which iOS draws in the bar. */
	search?: ReactNode;
	/** What the list leaves out. */
	note?: string;
	options: PickerOption[];
	selected: string;
	onSelect(id: string): void;
	refreshing: boolean;
	/** Settles once the list has been fetched again; iOS holds its spinner until then. */
	onRefresh(): Promise<void>;
	/** Said in place of the rows when there are none. */
	empty?: string;
	footer?: ReactNode;
}) {
	const t = useTheme();
	const styles = useThemedStyles(makeStyles);
	const { scheme } = useThemeState();
	const ios = Platform.OS === "ios";
	useAnnounceAlerts(ios ? alerts.map((alert) => alert.text) : []);
	const alertColor = { warning: t.amber, error: t.red };
	if (ios) {
		// Rows, not a section header: before iOS 26 a Form sets its headers in capitals.
		const notes = hint || alerts.length || loading || note ? (
			<FieldGroup.Section modifiers={[listSectionSpacing(0)]}>
				<VStack alignment="leading" spacing={space.sm} modifiers={[listRowBackground("transparent"), listRowInsets(noteInsets), listRowSeparator("hidden")]}>
					{hint ? <SwiftUIText modifiers={footnote(t.textSecondary)}>{hint}</SwiftUIText> : null}
					{alerts.map((alert, index) => <SwiftUIText key={index} modifiers={footnote(alertColor[alert.tone])}>{alert.text}</SwiftUIText>)}
					{loading ? <ProgressView modifiers={[accessibilityLabel(loading)]} /> : null}
					{note ? <SwiftUIText modifiers={footnote(t.textTertiary)}>{note}</SwiftUIText> : null}
				</VStack>
			</FieldGroup.Section>
		) : null;
		return (
			<View style={styles.screen}>
				{search}
				<ScreenHost style={styles.form} colorScheme={scheme}>
					<FieldGroup modifiers={[scrollContentBackground("hidden"), refreshable(onRefresh), keyboardClearance()]}>
						{notes}
						{options.length === 0 ? (
							<FieldGroup.Section>
								{empty ? <SwiftUIText modifiers={[secondaryForeground]}>{empty}</SwiftUIText> : null}
							</FieldGroup.Section>
						) : pickerSections(options).map((section, index) => (
							<FieldGroup.Section key={`${index}:${section.title ?? ""}`} title={section.title}>
								{section.options.map((option) => <OptionRow key={option.id} option={option} selected={option.id === selected} onSelect={onSelect} />)}
							</FieldGroup.Section>
						))}
						{footer}
					</FieldGroup>
				</ScreenHost>
			</View>
		);
	}
	return (
		<FlatList
			style={styles.list}
			data={options}
			// Prefixed, so a choice whose id is empty (the model picker's Auto) has a key.
			keyExtractor={(option) => `option:${option.id}`}
			// Keeps an Android drag with the list; without it the sheet's own pan
			// takes the gesture and dismisses instead of scrolling back up.
			nestedScrollEnabled
			// A row under the custom-model field must take the first tap while the
			// keyboard is up, rather than spend it on dismissing the keyboard.
			keyboardShouldPersistTaps="handled"
			contentContainerStyle={styles.content}
			refreshControl={<RefreshControl refreshing={refreshing} onRefresh={() => void onRefresh()} {...refreshControlColors(t)} />}
			ListHeaderComponent={
				<View style={styles.header}>
					<SheetHeader title={title} subtitle={hint} />
					{alerts.map((alert, index) => <Text key={index} accessibilityRole="alert" style={[styles.alert, { color: alertColor[alert.tone] }]}>{alert.text}</Text>)}
					{loading ? <Spinner size="large" accessibilityLabel={loading} style={styles.loading} /> : null}
					{search}
					{note ? <Text style={styles.note}>{note}</Text> : null}
				</View>
			}
			ListEmptyComponent={empty ? <Text style={styles.empty}>{empty}</Text> : undefined}
			ListFooterComponent={footer ? <View style={styles.footer}>{footer}</View> : undefined}
			renderItem={({ item, index }) => {
				const row = (
					<InlineHost matchContents={{ vertical: true }} style={styles.row} colorScheme={scheme}>
						<OptionRow option={item} selected={item.id === selected} onSelect={onSelect} />
					</InlineHost>
				);
				// A group's title rides on its first row.
				if (!item.section || options[index - 1]?.section === item.section) return row;
				return (
					<View>
						<Text accessibilityRole="header" style={styles.section}>{item.section}</Text>
						{row}
					</View>
				);
			}}
		/>
	);
}

function OptionRow({ option, selected, onSelect }: { option: PickerOption; selected: boolean; onSelect(id: string): void }) {
	const t = useTheme();
	if (Platform.OS === "ios") {
		// Every detail at one size: a bare string falls back to body size, and a
		// sheet mixing it with an amber one (accounts with their usage) read uneven.
		const detail = option.detail
			? <SwiftUIText modifiers={[font({ textStyle: "footnote" }), foregroundStyle(option.warn ? t.amber : { type: "color", color: "secondaryLabel" })]}>{option.detail}</SwiftUIText>
			: undefined;
		return (
			<ListItem
				onPress={option.disabled ? undefined : () => onSelect(option.id)}
				leading={option.mark}
				trailing={selected ? <AppSymbol name="checkmark" size={iconSize.md} color={t.accent} /> : undefined}
				supportingText={detail}
				modifiers={[
					...(selected ? [accessibilityAddTraits(["isSelected"])] : []),
					...(option.disabled ? [disabledModifier(true)] : []),
				]}
			>
				{option.title}
			</ListItem>
		);
	}
	const row = (
		// The row is one radio choice: the whole item selects, and TalkBack hears
		// a radio button and whether it is checked.
		<ComposeListItem
			colors={{ containerColor: "transparent" }}
			modifiers={option.disabled ? [alpha(stateOpacity.disabled)] : [selectable(selected, () => onSelect(option.id), "radioButton")]}
		>
			<ComposeListItem.LeadingContent><RadioButton selected={selected} /></ComposeListItem.LeadingContent>
			<ComposeListItem.HeadlineContent><ComposeText>{option.title}</ComposeText></ComposeListItem.HeadlineContent>
			{option.detail ? <ComposeListItem.SupportingContent><ComposeText color={option.warn ? t.amber : undefined}>{option.detail}</ComposeText></ComposeListItem.SupportingContent> : null}
			{option.mark ? <ComposeListItem.TrailingContent><RNHostView matchContents>{option.mark}</RNHostView></ComposeListItem.TrailingContent> : null}
		</ComposeListItem>
	);
	if (!option.disabled) return row;
	// A disabled click target, never pressed: Compose merges the row into one
	// node, so TalkBack reads the title with its status and says it is disabled.
	return <Surface onClick={ignore} enabled={false} color="transparent" modifiers={[fillMaxWidth()]}>{row}</Surface>;
}

function ignore() {}

const makeStyles = (t: Theme) => StyleSheet.create({
	// iOS sets the form's rows on the grouped background they are drawn for.
	screen: { flex: 1, backgroundColor: t.bgBase },
	header: { paddingHorizontal: sheetInset.horizontal, paddingTop: sheetInset.top, gap: space.sm },
	alert: { fontFamily: type.footnote.fontFamily, fontSize: type.footnote.fontSize, lineHeight: type.footnote.lineHeight },
	loading: { marginVertical: space.lg },
	note: { fontFamily: type.footnote.fontFamily, color: t.textTertiary, fontSize: type.footnote.fontSize, lineHeight: type.footnote.lineHeight },
	form: { flex: 1 },
	list: { flex: 1, backgroundColor: t.bgSurface },
	content: { paddingBottom: sheetInset.bottom },
	// Stretched by the list, not given a percentage width, which a Compose host
	// cannot take as a layout value.
	row: { alignSelf: "stretch" },
	footer: { paddingHorizontal: sheetInset.horizontal, paddingTop: space.lg },
	section: { fontFamily: type.footnote.fontFamily, color: t.textSecondary, fontSize: type.footnote.fontSize, lineHeight: type.footnote.lineHeight, paddingHorizontal: sheetInset.horizontal, paddingTop: space.lg, paddingBottom: space.xs },
	empty: { fontFamily: type.footnote.fontFamily, color: t.textTertiary, fontSize: type.footnote.fontSize, lineHeight: type.footnote.lineHeight, paddingHorizontal: sheetInset.horizontal, paddingVertical: space.md },
});
