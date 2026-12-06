package fr.rvier.hlekkr.ui

import androidx.compose.foundation.layout.Arrangement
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
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.Scheduler
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.launch
import org.json.JSONArray
import org.json.JSONObject

/**
 * The first screen answers one question, "is everything safe?", then lists
 * what needs the person: missing permissions, offered folders, problems.
 */
@Composable
fun StatusScreen(core: Core, nav: Nav) {
    val ctx = LocalContext.current
    val chrome = LocalChrome.current
    val st = polled { JSONObject(core.api("GET", "/status")) }
    val devices = polled(every = 5000) { JSONArray(core.api("GET", "/devices")).objects() }
    val requested = stringResource(R.string.sync_requested)
    Page(stringResource(R.string.app_name), actions = {
        IconButton(onClick = { Scheduler.syncNow(ctx); chrome.say(requested) }) {
            Icon(Glyphs.Sync, stringResource(R.string.sync_now))
        }
    }) { padding ->
        LazyColumn(
            Modifier.fillMaxSize(),
            contentPadding = padding.page(),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            if (st == null) return@LazyColumn
            item { Hero(st, devices, nav) }
            item { Permissions(compact = true) }
            val offered = st.optJSONArray("offered")?.objects().orEmpty()
            if (offered.isNotEmpty()) {
                item {
                    Group(stringResource(R.string.offered_title)) {
                        offered.forEach { o ->
                            val id = o.optString("id")
                            val by = devices?.firstOrNull { it.optString("id") == o.optString("device") }
                            Item(
                                o.optString("label").ifEmpty { id },
                                stringResource(R.string.offered_by, deviceName(by, o.optString("device"))),
                                icon = { Badge(Glyphs.Folder, Tone.GOOD) },
                                trailing = { Button(onClick = { nav.open("accept/$id") }) { Text(stringResource(R.string.accept)) } },
                            )
                        }
                    }
                }
            }
            val problems = st.optJSONArray("problems")?.objects().orEmpty()
            if (problems.isNotEmpty()) item { SectionTitle(stringResource(R.string.problems_title)) }
            items(problems) { p -> ProblemCard(core, p, nav) }
        }
    }
}

/** The state in one sentence, with what follows from it. */
@Composable
private fun Hero(st: JSONObject, peers: List<JSONObject>?, nav: Nav) {
    val devices = st.optInt("devices")
    val connected = st.optInt("connected")
    val (tone, title) = when {
        devices == 0 -> Tone.IDLE to stringResource(R.string.hero_alone)
        st.optString("state") == "error" -> Tone.BAD to stringResource(R.string.hero_error)
        st.optString("state") == "warning" -> Tone.ATTENTION to stringResource(R.string.hero_warning)
        st.optString("state") == "syncing" -> Tone.BUSY to stringResource(R.string.hero_syncing)
        else -> Tone.GOOD to stringResource(R.string.hero_ok)
    }
    Surface(shape = RoundedCornerShape(28.dp), color = tone.container().copy(alpha = 0.45f), modifier = Modifier.fillMaxWidth()) {
        Column(Modifier.padding(20.dp), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Badge(tone.glyph(), tone, 56)
                Spacer(Modifier.size(16.dp))
                Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(title, style = MaterialTheme.typography.titleLarge)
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
                    Text(line, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
            if (devices == 0) {
                Button(onClick = { nav.open("add-device") }, Modifier.fillMaxWidth()) {
                    Icon(Glyphs.Add, null, Modifier.size(18.dp))
                    Spacer(Modifier.size(8.dp))
                    Text(stringResource(R.string.add_device))
                }
                TextButton(onClick = { nav.open("restore") }, Modifier.fillMaxWidth()) {
                    Text(stringResource(R.string.hero_restore))
                }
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
    Surface(shape = RoundedCornerShape(20.dp), color = MaterialTheme.colorScheme.surfaceContainer, modifier = Modifier.fillMaxWidth()) {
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
