package com.smush.app

import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.automirrored.filled.ArrowForward
import androidx.compose.material.icons.automirrored.filled.List
import androidx.compose.material.icons.automirrored.filled.Send
import androidx.compose.material.icons.filled.Add
import androidx.compose.material.icons.filled.Check
import androidx.compose.material.icons.filled.Delete
import androidx.compose.material.icons.filled.Clear
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.Favorite
import androidx.compose.material.icons.filled.Home
import androidx.compose.material.icons.filled.Info
import androidx.compose.material.icons.filled.Lock
import androidx.compose.material.icons.filled.Person
import androidx.compose.material.icons.filled.PlayArrow
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material.icons.filled.Search
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material.icons.filled.Star
import androidx.compose.material.icons.filled.Warning
import androidx.compose.ui.graphics.vector.ImageVector

/**
 * Icon-name mapping (NATIVE-014). Every name in the ui-tree.v1 IconProps `name`
 * enum resolves to something the host can draw: a vector from the bundled
 * material-icons-core set, or a text glyph when the core set has no vector.
 * The mapping table is pure Kotlin; vectors load lazily so the mapping can be
 * unit-tested off-device.
 */
object UiIcons {
    /** All names the IconProps `name` enum allows. */
    val schemaNames = listOf(
        "mic", "check", "close", "plus", "minus", "trash", "gear", "back", "forward", "home",
        "list", "star", "heart", "info", "warning", "error", "refresh", "send", "search",
        "play", "pause", "stop", "cloud", "cloud-off", "lock", "unlock", "user", "bolt", "clock"
    )

    /** Glyphs used where material-icons-core ships no matching vector. */
    val fallbackGlyphs = mapOf(
        "mic" to "🎙", "minus" to "−", "pause" to "⏸",
        "stop" to "⏹", "cloud" to "☁", "cloud-off" to "☁̸", "unlock" to "🔓",
        "bolt" to "⚡", "clock" to "🕐"
    )

    /** Schema names that map onto a core material vector. */
    val vectorNames: Set<String> = setOf(
        "check", "close", "plus", "trash", "back", "forward", "home", "list", "star", "heart",
        "info", "warning", "error", "refresh", "send", "search", "play", "lock", "user",
        "gear"
    )

    private val vectors: Map<String, ImageVector> by lazy {
        mapOf(
            "check" to Icons.Filled.Check,
            "close" to Icons.Filled.Close,
            "plus" to Icons.Filled.Add,
            "trash" to Icons.Filled.Delete,
            "back" to Icons.AutoMirrored.Filled.ArrowBack,
            "forward" to Icons.AutoMirrored.Filled.ArrowForward,
            "home" to Icons.Filled.Home,
            "list" to Icons.AutoMirrored.Filled.List,
            "star" to Icons.Filled.Star,
            "info" to Icons.Filled.Info,
            "warning" to Icons.Filled.Warning,
            "error" to Icons.Filled.Clear,
            "refresh" to Icons.Filled.Refresh,
            "send" to Icons.AutoMirrored.Filled.Send,
            "search" to Icons.Filled.Search,
            "play" to Icons.Filled.PlayArrow,
            "lock" to Icons.Filled.Lock,
            "user" to Icons.Filled.Person,
            "heart" to Icons.Filled.Favorite,
            "gear" to Icons.Filled.Settings
        )
    }

    /** Vector for a schema icon name, or null when only a glyph fallback exists. */
    fun vector(name: String?): ImageVector? = name?.let { vectors[it] }

    /** Text glyph for a schema icon name without a core vector. */
    fun glyph(name: String?): String =
        name?.let { fallbackGlyphs[it] } ?: name?.takeIf { it.isNotEmpty() } ?: "?"

    /** True when every schema-allowed name has a vector or glyph mapping. */
    fun isFullyMapped(name: String): Boolean =
        vectorNames.contains(name) || fallbackGlyphs.containsKey(name)
}

/** Icon glyph shown for EmptyState `icon` (a free-form string in the schema). */
fun emptyStateIcon(name: String?): String? =
    name?.takeIf { it.isNotEmpty() }?.let { UiIcons.glyph(it) }

/** Vector for a Button `icon` prop naming a known icon. */
fun buttonIcon(name: String?): ImageVector? = UiIcons.vector(name)
