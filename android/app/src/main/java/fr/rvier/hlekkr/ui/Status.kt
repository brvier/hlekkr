package fr.rvier.hlekkr.ui

import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.graphics.drawscope.rotate
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.input.nestedscroll.nestedScroll
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.drawText
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.rememberTextMeasurer
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.Scheduler
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import org.json.JSONArray
import org.json.JSONObject

/**
 * The only top-level screen (D47). It answers "is everything safe?" first,
 * then shows what needs the person (missing permissions, problems), the
 * folders with those offered, and the devices. Adding goes through "+",
 * settings through the gear; pulling down synchronizes now.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun HomeScreen(core: Core, nav: Nav) {
    val ctx = LocalContext.current
    val chrome = LocalChrome.current
    val scope = rememberCoroutineScope()
    val st = polled { JSONObject(core.api("GET", "/status")) }
    val folders = polled { JSONArray(core.api("GET", "/folders")).objects() }
    val devices = polled(every = 5000) { JSONArray(core.api("GET", "/devices")).objects() }
    val requested = stringResource(R.string.sync_requested)
    var menu by remember { mutableStateOf(false) }
    var refreshing by remember { mutableStateOf(false) }
    val scroll = TopAppBarDefaults.pinnedScrollBehavior()
    val hasCamera = folders?.any { it.optString("path") == cameraDir } ?: true
    Scaffold(
        modifier = Modifier.nestedScroll(scroll.nestedScrollConnection),
        topBar = {
            TopAppBar(
                title = {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        val name = stringResource(R.string.app_name)
                        Text(runes(name.take(1)), color = MaterialTheme.colorScheme.secondary, modifier = Modifier.clearAndSetSemantics {})
                        Spacer(Modifier.size(8.dp))
                        Text(name.lowercase(), fontFamily = Mono, fontWeight = FontWeight.ExtraBold)
                    }
                },
                actions = {
                    Box {
                        IconButton(onClick = { menu = true }) { Icon(Glyphs.Add, stringResource(R.string.add_menu)) }
                        DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                            DropdownMenuItem(
                                text = { Text(stringResource(R.string.add_device)) },
                                leadingIcon = { Icon(Glyphs.Devices, null) },
                                onClick = { menu = false; nav.open("add-device") },
                            )
                            DropdownMenuItem(
                                text = { Text(stringResource(R.string.folder_new)) },
                                leadingIcon = { Icon(Glyphs.Folder, null) },
                                onClick = { menu = false; nav.open("new-folder") },
                            )
                            if (!hasCamera) {
                                DropdownMenuItem(
                                    text = { Text(stringResource(R.string.camera_title)) },
                                    leadingIcon = { Icon(Glyphs.Camera, null) },
                                    onClick = { menu = false; nav.open("camera") },
                                )
                            }
                        }
                    }
                    IconButton(onClick = { nav.open("settings") }) { Icon(Glyphs.Settings, stringResource(R.string.tab_settings)) }
                },
                scrollBehavior = scroll,
            )
        },
        snackbarHost = { SnackbarHost(chrome.snackbar) },
    ) { padding ->
        PullToRefreshBox(
            isRefreshing = refreshing,
            onRefresh = {
                refreshing = true
                Scheduler.syncNow(ctx)
                chrome.say(requested)
                // The synchronization runs in the background: the hero shows it.
                scope.launch { delay(800); refreshing = false }
            },
            modifier = Modifier.fillMaxSize().padding(top = padding.calculateTopPadding()),
        ) {
            LazyColumn(
                Modifier.fillMaxSize(),
                contentPadding = androidx.compose.foundation.layout.PaddingValues(
                    start = 16.dp, end = 16.dp, top = 4.dp, bottom = padding.calculateBottomPadding() + 32.dp,
                ),
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                if (st == null) return@LazyColumn
                item { Hero(st, devices, stringResource(R.string.app_name), nav) }
                item { Permissions(compact = true) }
                items(st.optJSONArray("problems")?.objects().orEmpty()) { p -> ProblemCard(core, p, nav) }
                if (folders != null) {
                    item { Heading(stringResource(R.string.tab_folders)) }
                    item { Folders(folders, st, devices, hasCamera, nav) }
                }
                if (devices != null) {
                    item {
                        Heading(stringResource(R.string.tab_devices), stringResource(R.string.see_all)) { nav.open("devices") }
                    }
                    item { DeviceCards(devices, nav) }
                }
            }
        }
    }
}

/** A section's title, after its first letter in a rune as on the site, with an optional link on its right. */
@Composable
private fun Heading(title: String, action: String? = null, onAction: (() -> Unit)? = null) {
    Row(Modifier.fillMaxWidth().padding(start = 4.dp, top = 12.dp), verticalAlignment = Alignment.CenterVertically) {
        Text(runes(title.take(1)), style = MaterialTheme.typography.titleLarge, color = MaterialTheme.colorScheme.secondary,
            modifier = Modifier.clearAndSetSemantics {})
        Spacer(Modifier.size(10.dp))
        Text(title, style = MaterialTheme.typography.titleLarge, modifier = Modifier.weight(1f))
        if (action != null && onAction != null) {
            TextButton(onClick = onAction) { Text("$action →", fontFamily = Mono, fontWeight = FontWeight.Bold) }
        }
    }
}

/** The state in one sentence, on the site's stone, with what follows from it. */
@Composable
private fun Hero(st: JSONObject, peers: List<JSONObject>?, name: String, nav: Nav) {
    val devices = st.optInt("devices")
    val connected = st.optInt("connected")
    val (tone, title) = when {
        devices == 0 -> Tone.IDLE to stringResource(R.string.hero_alone)
        st.optString("state") == "error" -> Tone.BAD to stringResource(R.string.hero_error)
        st.optString("state") == "warning" -> Tone.ATTENTION to stringResource(R.string.hero_warning)
        st.optString("state") == "syncing" -> Tone.BUSY to stringResource(R.string.hero_syncing)
        else -> Tone.GOOD to stringResource(R.string.hero_ok)
    }
    val net = st.optString("network")
    val line = when {
        devices == 0 -> stringResource(R.string.hero_alone_text)
        net == "none" -> stringResource(R.string.hero_offline)
        connected > 0 -> pluralStringResource(R.plurals.connected_devices, connected, connected) +
            if (net.isNotEmpty()) " · " + label("network_", net) else ""
        // A phone connects only to exchange: when it last did.
        else -> peers.orEmpty().map { it.optString("lastSeen") }.maxByOrNull { instant(it) ?: 0L }
            ?.let { ago(it) }?.let { stringResource(R.string.hero_last_contact, it) }
            ?: stringResource(R.string.hero_no_contact)
    }
    // The ring spells the group: this app's name, then the devices'.
    val ring = runes((listOf(name) + peers.orEmpty().map { deviceName(it) }).joinToString(" "))
    val c = stoneColors()
    Surface(
        shape = RoundedCornerShape(16.dp),
        color = c.card,
        border = BorderStroke(1.dp, c.border),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            Modifier.padding(horizontal = 20.dp, vertical = 24.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            RuneStone(tone, ring, c)
            Text(title, style = MaterialTheme.typography.headlineSmall, color = c.title, textAlign = TextAlign.Center)
            Text(line, style = MaterialTheme.typography.bodyMedium, color = c.text, textAlign = TextAlign.Center)
            if (devices == 0) {
                Button(
                    onClick = { nav.open("add-device") },
                    Modifier.fillMaxWidth().padding(top = 6.dp),
                    colors = ButtonDefaults.buttonColors(containerColor = c.action, contentColor = c.onAction),
                ) {
                    Icon(Glyphs.Add, null, Modifier.size(18.dp))
                    Spacer(Modifier.size(8.dp))
                    Text(stringResource(R.string.add_device), fontWeight = FontWeight.SemiBold)
                }
                TextButton(onClick = { nav.open("restore") }, Modifier.fillMaxWidth()) {
                    Text(stringResource(R.string.hero_restore), color = c.action)
                }
            }
        }
    }
}

/** The stone's colors: dark as on the site, or light with the light theme (D50). */
internal class StoneColors(
    val card: Color, val border: Color, val ring: Color, val rune: Color,
    val title: Color, val text: Color, val action: Color, val onAction: Color,
    val glyph: @Composable (Tone) -> Color,
)

@Composable
internal fun stoneColors(): StoneColors {
    val s = MaterialTheme.colorScheme
    return if (s.isDark()) {
        StoneColors(
            Gruvbox.Bg0h, Gruvbox.Bg1, Gruvbox.Bg2, Gruvbox.Bg4, Gruvbox.Fg, Gruvbox.Fg4, Gruvbox.Yellow, Gruvbox.Bg,
        ) { tone ->
            when (tone) {
                Tone.GOOD -> Gruvbox.Aqua
                Tone.BUSY -> Gruvbox.Yellow
                Tone.ATTENTION -> Gruvbox.Orange
                Tone.BAD -> Gruvbox.Red
                Tone.IDLE -> Gruvbox.Gray
            }
        }
    } else {
        // Gruvbox light's bg3 rings and gray runes, the glyph in the shades that read on it.
        StoneColors(
            s.surfaceContainer, s.outlineVariant, Color(0xFFBDAE93), Gruvbox.Gray, s.onSurface, s.onSurfaceVariant,
            s.primary, s.onPrimary,
        ) { tone -> tone.color() }
    }
}

/**
 * The site's rune stone: two rings and the group's names in runes between
 * them, turning while files move, around the state's glyph in a glow of its
 * color (aqua safe, yellow moving, orange to check, red in error). The tour
 * (D53) shows it still, around another [icon], or around nothing (null) for
 * what the caller draws over it.
 */
@Composable
internal fun RuneStone(
    tone: Tone,
    ring: String,
    c: StoneColors,
    icon: ImageVector? = tone.glyph(),
    moving: Boolean = tone == Tone.BUSY,
) {
    val glyphColor = c.glyph(tone)
    val motion = rememberInfiniteTransition(label = "stone")
    val turn = if (moving) {
        motion.animateFloat(0f, 360f, infiniteRepeatable(tween(24_000, easing = LinearEasing)), label = "turn")
    } else {
        null
    }
    val glow = if (moving) {
        motion.animateFloat(1f, 0.55f, infiniteRepeatable(tween(1300), RepeatMode.Reverse), label = "glow")
    } else {
        null
    }
    val measurer = rememberTextMeasurer()
    val glyphs = remember(ring, measurer, c.rune) {
        val base = if (ring.isEmpty()) "" else "$ring᛫"
        // About forty runes around, the names repeated to fill the ring.
        val text = if (base.isEmpty()) "" else base.repeat(maxOf(1, (40 + base.length / 2) / base.length))
        text.map { measurer.measure(it.toString(), TextStyle(fontSize = 12.sp, color = c.rune)) }
    }
    Box(Modifier.size(156.dp), contentAlignment = Alignment.Center) {
        Canvas(Modifier.size(156.dp)) {
            val line = 1.dp.toPx()
            val outer = size.minDimension / 2 - line
            val inner = outer - 24.dp.toPx()
            drawCircle(c.ring, outer, center, style = Stroke(line))
            drawCircle(c.ring, inner, center, style = Stroke(line))
            val g = inner * 0.85f
            drawCircle(
                Brush.radialGradient(listOf(glyphColor.copy(alpha = 0.30f * (glow?.value ?: 0.8f)), Color.Transparent), center, g),
                g, center,
            )
            val mid = (outer + inner) / 2
            val start = turn?.value ?: 0f
            glyphs.forEachIndexed { i, layout ->
                rotate(start + i * 360f / glyphs.size, center) {
                    drawText(layout, topLeft = Offset(center.x - layout.size.width / 2f, center.y - mid - layout.size.height / 2f))
                }
            }
        }
        if (icon != null) Icon(icon, null, Modifier.size(48.dp), tint = glyphColor)
    }
}

/**
 * The folders: those synchronized, those offered by another device, the
 * camera backup if not set up yet, and the offers set aside.
 */
@Composable
private fun Folders(folders: List<JSONObject>, st: JSONObject, devices: List<JSONObject>?, hasCamera: Boolean, nav: Nav) {
    val offered = st.optJSONArray("offered")?.objects().orEmpty()
    val ignored = st.optJSONArray("ignored")?.objects().orEmpty()
    Group {
        if (folders.isEmpty() && offered.isEmpty()) Note(stringResource(R.string.folders_empty))
        folders.forEach { f ->
            val tone = folderTone(f)
            val type = f.optString("type")
            val detail = listOfNotNull(
                folderState(f),
                if (type != "sendreceive") label("type_", type) else null,
                f.optInt("localFiles").let { pluralStringResource(R.plurals.folder_files_short, it, it, size(f.optLong("localBytes"))) },
            ).joinToString(" · ")
            Item(
                folderTitle(f),
                detail,
                icon = { FolderTile(f) },
                supportingColor = if (tone == Tone.BAD || tone == Tone.ATTENTION) tone.color() else MaterialTheme.colorScheme.onSurfaceVariant,
                onClick = { nav.open("folder/${f.optString("id")}") },
            )
        }
        offered.forEach { o ->
            val id = o.optString("id")
            val by = devices?.firstOrNull { it.optString("id") == o.optString("device") }
            Item(
                o.optString("label").ifEmpty { id },
                stringResource(R.string.offered_by, deviceName(by, o.optString("device"))),
                icon = { Tile(Glyphs.Folder, TileStyle.NEUTRAL) },
                trailing = {
                    OutlinedButton(onClick = { nav.open("accept/$id") }, border = BorderStroke(1.5.dp, MaterialTheme.colorScheme.primary)) {
                        Text(stringResource(R.string.accept), fontWeight = FontWeight.SemiBold)
                    }
                },
            )
        }
        if (!hasCamera) {
            Item(
                stringResource(R.string.camera_title),
                stringResource(R.string.camera_promo),
                icon = { Tile(Glyphs.Camera, TileStyle.YELLOW) },
                onClick = { nav.open("camera") },
            )
        }
        ignored.forEach { o ->
            val id = o.optString("id")
            val by = devices?.firstOrNull { it.optString("id") == o.optString("device") }
            Item(
                o.optString("label").ifEmpty { id },
                stringResource(R.string.ignored_by, deviceName(by, o.optString("device"))),
                icon = { Tile(Glyphs.Folder, TileStyle.NEUTRAL) },
                onClick = { nav.open("accept/$id") },
            )
        }
    }
}

/** Up to three devices, connected first; all of them in "Tout voir". */
@Composable
private fun DeviceCards(devices: List<JSONObject>, nav: Nav) {
    if (devices.isEmpty()) {
        Group {
            Item(stringResource(R.string.add_device), icon = { Tile(Glyphs.Add, TileStyle.NEUTRAL) }, onClick = { nav.open("add-device") })
        }
        return
    }
    val shown = devices.sortedByDescending { it.optBoolean("connected") }.take(3)
    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(10.dp)) {
        // Fewer devices, wider cards: a name fits whole.
        shown.forEach { d -> DeviceCard(d, Modifier.weight(1f)) { nav.open("device/" + d.optString("id")) } }
    }
}

@Composable
private fun DeviceCard(d: JSONObject, modifier: Modifier, onClick: () -> Unit) {
    val connected = d.optBoolean("connected")
    val seen = if (connected) stringResource(R.string.connected_now)
    else ago(d.optString("lastSeen"))?.let { stringResource(R.string.last_seen, it) } ?: stringResource(R.string.never_seen)
    Surface(
        onClick = onClick,
        shape = RoundedCornerShape(12.dp),
        color = MaterialTheme.colorScheme.surfaceContainer,
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
        modifier = modifier,
    ) {
        Column(Modifier.padding(horizontal = 12.dp, vertical = 14.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Icon(if (d.optString("trust") == "untrusted") Glyphs.Lock else Glyphs.Devices, null, Modifier.size(26.dp))
            Text(deviceName(d), style = MaterialTheme.typography.titleSmall, fontFamily = Mono, fontWeight = FontWeight.Bold,
                maxLines = 1, overflow = TextOverflow.Ellipsis)
            Row {
                Dot(connected, Modifier.padding(top = 4.dp))
                Spacer(Modifier.size(6.dp))
                Text(seen, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 2, overflow = TextOverflow.Ellipsis)
            }
        }
    }
}

/** A problem: what, where, from which device, and the action it calls for. */
@Composable
private fun ProblemCard(core: Core, p: JSONObject, nav: Nav) {
    val ctx = LocalContext.current
    val chrome = LocalChrome.current
    val scope = rememberCoroutineScope()
    val tone = if (p.optString("level") == "error") Tone.BAD else Tone.ATTENTION
    // Another device's problem (a hub without a screen, say): its name, and
    // when it made its list.
    val source = p.optString("source")
    val folder = p.optString("folder")
    val action = p.optString("action")
    Surface(
        shape = RoundedCornerShape(12.dp),
        color = MaterialTheme.colorScheme.surfaceContainer,
        border = BorderStroke(1.dp, MaterialTheme.colorScheme.outlineVariant),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(Modifier.padding(start = 16.dp, end = 8.dp, top = 16.dp, bottom = 4.dp)) {
            Row(verticalAlignment = Alignment.Top) {
                Badge(tone.glyph(), tone)
                Spacer(Modifier.size(16.dp))
                Column(Modifier.weight(1f).padding(end = 8.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Text(label("problem_", p.optString("kind")), style = MaterialTheme.typography.titleMedium)
                    val place = listOf(folder, p.optString("name")).filter { it.isNotEmpty() }.joinToString(" › ")
                    if (place.isNotEmpty()) Text(place, style = MaterialTheme.typography.labelLarge, color = tone.color())
                    if (p.optString("message").isNotEmpty()) {
                        Text(p.optString("message"), style = MaterialTheme.typography.bodyMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                    if (source.isNotEmpty()) {
                        val who = p.optString("sourceName").ifEmpty { source.take(7) }
                        val line = ago(p.optString("reported"))?.let { stringResource(R.string.reported_by_at, who, it) }
                            ?: stringResource(R.string.reported_by, who)
                        Text(line, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
            }
            Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.End) {
                if (source.isEmpty() && folder.isNotEmpty() && action in setOf("rescan", "confirm-deletions", "resolve-conflict")) {
                    TextButton(onClick = { nav.open("folder/$folder") }) { Text(stringResource(R.string.open_folder)) }
                }
                if (action == "dismiss") {
                    TextButton(onClick = {
                        scope.launch {
                            runCatching {
                                core.api("POST", "/problems/dismiss", JSONObject().put("kind", p.optString("kind"))
                                    .put("folder", folder).put("device", p.optString("device")).put("source", source))
                            }.onFailure { chrome.say(friendly(ctx, it)) }
                        }
                    }) { Text(stringResource(R.string.dismiss)) }
                }
                if (p.optString("kind") == "no-recovery-sheet" && source.isEmpty()) {
                    TextButton(onClick = { nav.open("sheet") }) { Text(stringResource(R.string.sheet_create)) }
                }
            }
        }
    }
}
