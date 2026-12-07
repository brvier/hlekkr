package fr.rvier.hlekkr.ui

import androidx.compose.foundation.background
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Typography
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.em
import java.text.Normalizer

/**
 * The style of the author's site (D47): Gruvbox, dark as the site, light as
 * its light variant, yellow for what acts, orange for the runes. A few shades
 * are darker or lighter than Gruvbox's own so that text reads (4.5:1).
 */
object Gruvbox {
    // Dark, as the site.
    val Bg0h = Color(0xFF1D2021)
    val Bg = Color(0xFF282828)
    val Bg0s = Color(0xFF32302F)
    val Bg1 = Color(0xFF3C3836)
    val Bg2 = Color(0xFF504945)
    val Bg4 = Color(0xFF7C6F64)
    val Fg = Color(0xFFEBDBB2)
    val Fg4 = Color(0xFFA89984)
    val Gray = Color(0xFF928374)
    val Yellow = Color(0xFFFABD2F)
    val Orange = Color(0xFFFE8019)
    val Red = Color(0xFFFB4934)
    val Aqua = Color(0xFF8EC07C)
}

private val DarkColors = darkColorScheme(
    primary = Gruvbox.Yellow, onPrimary = Gruvbox.Bg,
    primaryContainer = Gruvbox.Bg2, onPrimaryContainer = Gruvbox.Yellow,
    inversePrimary = Color(0xFF946000),
    secondary = Gruvbox.Orange, onSecondary = Gruvbox.Bg,
    secondaryContainer = Gruvbox.Bg1, onSecondaryContainer = Gruvbox.Fg,
    tertiary = Gruvbox.Aqua, onTertiary = Gruvbox.Bg,
    tertiaryContainer = Color(0xFF3B4439), onTertiaryContainer = Gruvbox.Aqua,
    background = Gruvbox.Bg, onBackground = Gruvbox.Fg,
    surface = Gruvbox.Bg, onSurface = Gruvbox.Fg,
    surfaceVariant = Gruvbox.Bg1, onSurfaceVariant = Gruvbox.Fg4,
    surfaceTint = Gruvbox.Bg,
    inverseSurface = Gruvbox.Fg, inverseOnSurface = Gruvbox.Bg,
    error = Color(0xFFFC7A68), onError = Gruvbox.Bg,
    errorContainer = Color(0xFF4A2420), onErrorContainer = Color(0xFFFBB4A8),
    outline = Gruvbox.Bg4, outlineVariant = Gruvbox.Bg1,
    surfaceBright = Gruvbox.Bg1, surfaceDim = Gruvbox.Bg0h,
    surfaceContainerLowest = Gruvbox.Bg0h, surfaceContainerLow = Gruvbox.Bg,
    surfaceContainer = Gruvbox.Bg0s, surfaceContainerHigh = Gruvbox.Bg0s,
    surfaceContainerHighest = Gruvbox.Bg1,
)

// Light: Gruvbox's light theme in its "hard" variant, the page in bg0_h and
// the cards and tiles a little paler than Gruvbox's own, so that the yellow
// stays in the accents rather than everywhere (D50).
private object Paper {
    val Page = Color(0xFFF9F5D7)
    val Card = Color(0xFFFCFAEE)
    val Tile = Color(0xFFEFE9D4)
    val Line = Color(0xFFE6DFC8)
}

private val LightColors = lightColorScheme(
    primary = Color(0xFF946000), onPrimary = Paper.Page,
    primaryContainer = Paper.Tile, onPrimaryContainer = Color(0xFF7A4F00),
    inversePrimary = Gruvbox.Yellow,
    secondary = Color(0xFF9A4A08), onSecondary = Paper.Page,
    secondaryContainer = Paper.Tile, onSecondaryContainer = Color(0xFF4F3829),
    tertiary = Color(0xFF3F6650), onTertiary = Paper.Page,
    tertiaryContainer = Color(0xFFE2E6C2), onTertiaryContainer = Color(0xFF3F6650),
    background = Paper.Page, onBackground = Color(0xFF4F3829),
    surface = Paper.Page, onSurface = Color(0xFF4F3829),
    surfaceVariant = Paper.Tile, onSurfaceVariant = Color(0xFF6F6156),
    surfaceTint = Paper.Page,
    inverseSurface = Gruvbox.Bg1, inverseOnSurface = Paper.Page,
    error = Color(0xFF9D0006), onError = Paper.Page,
    errorContainer = Color(0xFFF6D7C7), onErrorContainer = Color(0xFF7D0004),
    outline = Gruvbox.Fg4, outlineVariant = Paper.Line,
    surfaceBright = Paper.Card, surfaceDim = Paper.Line,
    surfaceContainerLowest = Paper.Card, surfaceContainerLow = Paper.Page,
    surfaceContainer = Paper.Card, surfaceContainerHigh = Paper.Card,
    surfaceContainerHighest = Paper.Tile,
)

/** Bold, tight titles as on the site; the rest as Android sets it. */
private val AppTypography = Typography().let { t ->
    t.copy(
        headlineMedium = t.headlineMedium.copy(fontWeight = FontWeight.ExtraBold, letterSpacing = (-0.02).em),
        headlineSmall = t.headlineSmall.copy(fontWeight = FontWeight.ExtraBold, letterSpacing = (-0.02).em),
        titleLarge = t.titleLarge.copy(fontWeight = FontWeight.ExtraBold, letterSpacing = (-0.015).em),
    )
}

/** Monospace, for names and short facts, as on the site. */
val Mono = FontFamily.Monospace

/** The site's style, light or dark as the phone is set (D47). */
@Composable
fun AppTheme(content: @Composable () -> Unit) {
    MaterialTheme(
        colorScheme = if (isSystemInDarkTheme()) DarkColors else LightColors,
        typography = AppTypography,
        content = content,
    )
}

/** Whether the dark scheme is in use. */
fun androidx.compose.material3.ColorScheme.isDark(): Boolean =
    (surface.red + surface.green + surface.blue) / 3 < 0.5f

/**
 * Latin letters in Elder Futhark, as on the site: a decoration, never the
 * only way something is said. Accents go; anything else is a separator.
 */
fun runes(text: String): String {
    val plain = Normalizer.normalize(text.lowercase(), Normalizer.Form.NFD).filter { it.code < 0x300 || it.code > 0x36F }
    val out = StringBuilder()
    for (ch in plain) {
        val r = RUNES[ch]
        when {
            r != null -> out.append(r)
            out.isNotEmpty() && out.last() != '᛫' -> out.append('᛫')
        }
    }
    return out.toString().trimEnd('᛫')
}

private val RUNES = mapOf(
    'a' to 'ᚨ', 'b' to 'ᛒ', 'c' to 'ᚲ', 'd' to 'ᛞ', 'e' to 'ᛖ', 'f' to 'ᚠ', 'g' to 'ᚷ', 'h' to 'ᚺ', 'i' to 'ᛁ',
    'j' to 'ᛃ', 'k' to 'ᚲ', 'l' to 'ᛚ', 'm' to 'ᛗ', 'n' to 'ᚾ', 'o' to 'ᛟ', 'p' to 'ᛈ', 'q' to 'ᚲ', 'r' to 'ᚱ',
    's' to 'ᛊ', 't' to 'ᛏ', 'u' to 'ᚢ', 'v' to 'ᚹ', 'w' to 'ᚹ', 'x' to 'ᛉ', 'y' to 'ᛃ', 'z' to 'ᛉ',
    '0' to 'ᛟ', '1' to 'ᛁ', '2' to 'ᛏ', '3' to 'ᚦ', '4' to 'ᚠ', '5' to 'ᚠ', '6' to 'ᛊ', '7' to 'ᛊ', '8' to 'ᛖ', '9' to 'ᚾ',
)

/** The color of a [Tile]'s icon. */
enum class TileStyle { YELLOW, AQUA, ORANGE, NEUTRAL }

/** An icon on a rounded square: what a row is about. */
@Composable
fun Tile(icon: ImageVector, style: TileStyle, size: Int = 40) {
    val scheme = MaterialTheme.colorScheme
    val tint = when (style) {
        TileStyle.YELLOW -> scheme.primary
        TileStyle.AQUA -> scheme.tertiary
        TileStyle.ORANGE -> scheme.secondary
        TileStyle.NEUTRAL -> scheme.onSurfaceVariant
    }
    Box(
        Modifier.size(size.dp).clip(RoundedCornerShape((size * 0.25f).dp)).background(scheme.surfaceContainerHighest),
        contentAlignment = Alignment.Center,
    ) {
        Icon(icon, null, Modifier.size((size * 0.55f).dp), tint = tint)
    }
}
