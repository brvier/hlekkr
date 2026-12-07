package fr.rvier.hlekkr.ui

import android.content.Context
import androidx.activity.compose.BackHandler
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.pager.HorizontalPager
import androidx.compose.foundation.pager.rememberPagerState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.CoreHolder
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.launch
import org.json.JSONObject

/**
 * The first-use tour (D53): what the app does, how devices are linked, what
 * is shared and what background work needs, in four pages. It opens by
 * itself once, on a phone linked to nothing; Réglages opens it again.
 */
object Intro {
    private const val PREFS = "intro"
    private const val KEY_SEEN = "seen"

    private fun prefs(context: Context) = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)

    /** The tour was finished or skipped, or this phone never needed it. */
    fun markSeen(context: Context) = prefs(context).edit().putBoolean(KEY_SEEN, true).apply()

    /**
     * Whether the tour opens by itself: never seen, on a phone with no device
     * and no folder. A phone that already has either (the app was updated)
     * is not a first use: the tour counts as seen. If the core does not
     * answer, the question is asked again at the next start.
     */
    suspend fun due(context: Context, core: Core): Boolean {
        if (prefs(context).getBoolean(KEY_SEEN, false)) return false
        val st = runCatching { JSONObject(core.api("GET", "/status")) }.getOrNull() ?: return false
        if (st.optInt("devices") == 0 && st.optInt("folders") == 0) return true
        markSeen(context)
        return false
    }
}

/** One line of a page: an icon, a title and a sentence. */
private class IntroPoint(val icon: ImageVector, val style: TileStyle, val title: String, val text: String)

/** A page of the tour; [permissions]: the page ends with the permissions and their buttons. */
private class IntroPage(
    val icon: ImageVector?,
    val tone: Tone,
    val title: String,
    val text: String,
    val points: List<IntroPoint> = emptyList(),
    val permissions: Boolean = false,
)

@Composable
private fun introPages(): List<IntroPage> {
    val brand = CoreHolder.brand
    val name = stringResource(R.string.app_name)
    return listOf(
        // What it is, under the app's own icon: the stone, its name in runes
        // and the links.
        IntroPage(
            null, Tone.ATTENTION,
            stringResource(R.string.intro_what_title),
            stringResource(R.string.intro_what_text, name),
            listOf(
                IntroPoint(Glyphs.Lock, TileStyle.AQUA, stringResource(R.string.intro_what_private),
                    stringResource(R.string.intro_what_private_text)),
                IntroPoint(Glyphs.Sync, TileStyle.YELLOW, stringResource(R.string.intro_what_both),
                    stringResource(R.string.intro_what_both_text)),
                IntroPoint(Glyphs.Warning, TileStyle.ORANGE, stringResource(R.string.intro_what_visible),
                    stringResource(R.string.intro_what_visible_text)),
            ),
        ),
        // The group: how devices are linked, and the untrusted node.
        IntroPage(
            Glyphs.Devices, Tone.BUSY,
            stringResource(R.string.intro_group_title),
            stringResource(R.string.intro_group_text),
            listOf(
                IntroPoint(Glyphs.Scan, TileStyle.YELLOW, stringResource(R.string.intro_group_scan),
                    stringResource(R.string.scan_where, brand.optString("displayName"), brand.optString("cli"))),
                IntroPoint(Glyphs.Code, TileStyle.NEUTRAL, stringResource(R.string.intro_group_show),
                    stringResource(R.string.add_show_text)),
                IntroPoint(Glyphs.Lock, TileStyle.AQUA, stringResource(R.string.intro_group_node),
                    stringResource(R.string.intro_group_node_text)),
            ),
        ),
        // The folders: nothing comes or goes unasked.
        IntroPage(
            Glyphs.Folder, Tone.ATTENTION,
            stringResource(R.string.intro_folders_title),
            stringResource(R.string.intro_folders_text),
            listOf(
                IntroPoint(Glyphs.Folder, TileStyle.NEUTRAL, stringResource(R.string.intro_folders_offer),
                    stringResource(R.string.intro_folders_offer_text)),
                IntroPoint(Glyphs.Camera, TileStyle.YELLOW, stringResource(R.string.camera_title),
                    stringResource(R.string.camera_promo)),
                IntroPoint(Glyphs.Restore, TileStyle.AQUA, stringResource(R.string.intro_folders_trash),
                    stringResource(R.string.intro_folders_trash_text)),
            ),
        ),
        // Background work: the permissions, granted from here.
        IntroPage(
            Glyphs.Check, Tone.GOOD,
            stringResource(R.string.intro_background_title),
            stringResource(R.string.intro_background_text),
            permissions = true,
        ),
    )
}

/**
 * The tour. [first]: it opened by itself, and ends on adding a device
 * ([onAddDevice]) or on "later"; otherwise it was opened from Réglages and
 * only closes ([onClose]). Back goes one page back.
 */
@Composable
fun IntroScreen(first: Boolean, onClose: () -> Unit, onAddDevice: () -> Unit = onClose) {
    val pages = introPages()
    val pager = rememberPagerState { pages.size }
    val scope = rememberCoroutineScope()
    val last = pager.currentPage == pages.lastIndex
    BackHandler(enabled = pager.currentPage > 0) {
        scope.launch { pager.animateScrollToPage(pager.currentPage - 1) }
    }
    Surface(Modifier.fillMaxSize(), color = MaterialTheme.colorScheme.background) {
        Column(Modifier.fillMaxSize().safeDrawingPadding(), horizontalAlignment = Alignment.CenterHorizontally) {
            HorizontalPager(pager, Modifier.weight(1f).fillMaxWidth()) { i -> IntroPageContent(pages[i]) }
            Steps(pager.currentPage, pages.size)
            Column(Modifier.fillMaxWidth().padding(horizontal = 24.dp).padding(top = 12.dp, bottom = 8.dp)) {
                Button(
                    onClick = {
                        when {
                            !last -> scope.launch { pager.animateScrollToPage(pager.currentPage + 1) }
                            first -> onAddDevice()
                            else -> onClose()
                        }
                    },
                    Modifier.fillMaxWidth(),
                ) {
                    if (last && first) {
                        Icon(Glyphs.Add, null, Modifier.size(18.dp))
                        Spacer(Modifier.width(8.dp))
                    }
                    Text(
                        stringResource(if (!last) R.string.next else if (first) R.string.add_device else R.string.done),
                        fontWeight = FontWeight.SemiBold,
                    )
                }
                // The way out, at the same place on every page.
                Box(Modifier.fillMaxWidth().heightIn(min = 48.dp), contentAlignment = Alignment.Center) {
                    val out = when {
                        first && last -> R.string.intro_later
                        first -> R.string.intro_skip
                        !last -> R.string.close
                        else -> null
                    }
                    if (out != null) TextButton(onClick = onClose) { Text(stringResource(out)) }
                }
            }
        }
    }
}

@Composable
private fun IntroPageContent(page: IntroPage) {
    Column(
        Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(horizontal = 24.dp, vertical = 24.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.spacedBy(16.dp),
    ) {
        // The home screen's stone, still, around what the page is about: the
        // page's title in runes, or the app's name around its links.
        Box(contentAlignment = Alignment.Center) {
            val ring = if (page.icon == null) stringResource(R.string.app_name) else page.title
            RuneStone(page.tone, runes(ring), stoneColors(), icon = page.icon, moving = false)
            if (page.icon == null) {
                Image(painterResource(R.drawable.ic_launcher_foreground), null, Modifier.size(156.dp))
            }
        }
        Text(
            page.title,
            style = MaterialTheme.typography.headlineSmall,
            textAlign = TextAlign.Center,
            modifier = Modifier.semantics { heading() },
        )
        Text(
            page.text,
            style = MaterialTheme.typography.bodyLarge,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
        )
        if (page.points.isNotEmpty()) {
            Group {
                page.points.forEach { p -> Item(p.title, p.text, icon = { Tile(p.icon, p.style) }) }
            }
        }
        if (page.permissions) Permissions(compact = false)
    }
}

/** Where the person is in the tour: a dot per page, read as "Étape 2 sur 4". */
@Composable
private fun Steps(current: Int, count: Int) {
    val label = stringResource(R.string.intro_step, current + 1, count)
    Row(
        Modifier.padding(top = 8.dp).clearAndSetSemantics { contentDescription = label },
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        repeat(count) { i ->
            Box(
                Modifier.size(8.dp).clip(CircleShape).background(
                    if (i == current) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.outlineVariant
                )
            )
        }
    }
}
