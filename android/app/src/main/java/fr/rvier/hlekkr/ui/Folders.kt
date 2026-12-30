package fr.rvier.hlekkr.ui

import android.net.Uri
import android.os.Environment
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Checkbox
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import org.json.JSONArray
import org.json.JSONObject
import java.time.OffsetDateTime
import java.time.format.DateTimeFormatter
import java.time.format.FormatStyle

/** What a folder's state means to the person. */
fun folderTone(f: JSONObject): Tone {
    val problems = (f.optJSONArray("errors")?.length() ?: 0) + (f.optJSONArray("conflicts")?.length() ?: 0)
    return when {
        f.optBoolean("paused") -> Tone.IDLE
        f.optString("state") == "error" || problems > 0 -> Tone.BAD
        f.optBoolean("waitingNetwork") || (f.optInt("pendingDeletions") > 0) -> Tone.ATTENTION
        f.optString("state") in setOf("scanning", "syncing") || f.optInt("needFiles") + f.optInt("needDeletions") > 0 -> Tone.BUSY
        else -> Tone.GOOD
    }
}

/** A folder's state in a few words: suspended or not, then the most pressing thing first. */
@Composable
fun folderState(f: JSONObject): String {
    val errors = f.optJSONArray("errors")?.length() ?: 0
    val conflicts = f.optJSONArray("conflicts")?.length() ?: 0
    val need = f.optInt("needFiles") + f.optInt("needDeletions")
    return listOfNotNull(
        if (f.optBoolean("paused")) stringResource(R.string.folder_paused) else null,
        if (errors > 0) pluralStringResource(R.plurals.files_in_error, errors, errors) else null,
        if (conflicts > 0) pluralStringResource(R.plurals.conflicts, conflicts, conflicts) else null,
    ).joinToString(", ").ifEmpty {
        when {
            f.optBoolean("waitingNetwork") -> stringResource(R.string.waiting_wifi)
            need > 0 -> pluralStringResource(R.plurals.to_receive, need, need)
            else -> label("folder_state_", f.optString("state"))
        }
    }
}

/** A folder's tile (D47): the camera in yellow, a vault in orange, the others in aqua. */
@Composable
fun FolderTile(f: JSONObject, size: Int = 40) = when {
    f.optString("path") == cameraDir -> Tile(Glyphs.Camera, TileStyle.YELLOW, size)
    f.optString("type") == "vault" -> Tile(Glyphs.Lock, TileStyle.ORANGE, size)
    else -> Tile(Glyphs.Folder, TileStyle.AQUA, size)
}

/**
 * Backs up the camera folder: send-only; on mobile data, photos go out and
 * files over the size limit (videos) wait for Wi-Fi.
 */
@Composable
fun CameraSetupScreen(core: Core, screen: Screen, nav: Nav) {
    val chrome = LocalChrome.current
    val devices = polled { JSONArray(core.api("GET", "/devices")).objects() }
    val status = polled { JSONObject(core.api("GET", "/status")) }
    val allFiles = polled(every = 1500) { Environment.isExternalStorageManager() }
    var chosen by rememberSaveable { mutableStateOf<Set<String>?>(null) }
    var wifiOnly by rememberSaveable { mutableStateOf(false) }
    var maxSize by rememberSaveable { mutableLongStateOf(DEFAULT_MOBILE_MAX) }
    val folderLabel = stringResource(R.string.camera_label, status?.optString("name").orEmpty())
    // Every trusted device is chosen to begin with.
    if (chosen == null && devices != null) chosen = devices.filter { it.optString("trust") != "untrusted" }.map { it.optString("id") }.toSet()
    Page(stringResource(R.string.camera_title), onBack = nav::back) { padding ->
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).padding(padding).padding(16.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            Text(stringResource(R.string.camera_text, prettyPath(cameraDir)), style = MaterialTheme.typography.bodyLarge)
            Group {
                Item(stringResource(R.string.camera_deleted_title), stringResource(R.string.camera_deleted),
                    icon = { Badge(Glyphs.Warning, Tone.ATTENTION) })
            }
            Permissions(compact = true, only = setOf("files"))
            if (devices != null && devices.isEmpty()) {
                Group { Note(stringResource(R.string.camera_no_device)) }
                Button(onClick = { nav.replace(screen, "add-device") }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.add_device)) }
                return@Column
            }
            Group(stringResource(R.string.camera_to)) {
                devices.orEmpty().forEach { d ->
                    val id = d.optString("id")
                    val on = id in chosen.orEmpty()
                    Item(
                        deviceName(d),
                        label("trust_", d.optString("trust")),
                        onClick = { chosen = if (on) chosen.orEmpty() - id else chosen.orEmpty() + id },
                        trailing = { Checkbox(checked = on, onCheckedChange = null) },
                    )
                }
            }
            Group { NetworkPolicyItem(wifiOnly, maxSize) { w, m -> wifiOnly = w; maxSize = m } }
            ErrorText(screen.error)
            val ready = !screen.busy && allFiles == true && chosen.orEmpty().isNotEmpty() && status != null
            Button(enabled = ready, modifier = Modifier.fillMaxWidth(), onClick = {
                chrome.submit(then = { nav.replace(screen, "folder/$it") }) {
                    val me = status!!.optString("deviceId").replace("-", "").take(7).lowercase()
                    val id = "photos-$me"
                    core.api("POST", "/folders", JSONObject()
                        .put("id", id)
                        .put("label", folderLabel)
                        .put("path", cameraDir)
                        .put("type", "sendonly")
                        .put("network", if (wifiOnly) "wifi-only" else "any")
                        .put("mobileMaxFileSize", if (wifiOnly) 0 else maxSize)
                        .put("devices", JSONArray(chosen.orEmpty().toList())))
                    id
                }
            }) { Text(stringResource(R.string.camera_start)) }
        }
    }
}

/** A short local date and time for an RFC 3339 time from the core. */
private fun date(iso: String): String =
    runCatching {
        OffsetDateTime.parse(iso).atZoneSameInstant(java.time.ZoneId.systemDefault())
            .format(DateTimeFormatter.ofLocalizedDateTime(FormatStyle.SHORT))
    }.getOrDefault(iso)

/** Files of a folder as the core lists them, and whether it has [more]. */
private class Listing(val files: List<JSONObject>, val more: Boolean)

/** The first [count] files the core lists for [query], read a page at a time. */
private suspend fun listFiles(core: Core, id: String, query: String, count: Int): Listing {
    // By name: a file changed between two pages can be on both.
    val files = LinkedHashMap<String, JSONObject>()
    var after = ""
    do {
        val limit = minOf(count - files.size, 1000)
        val page = JSONObject(core.api("GET", "/folders/$id/files?$query&limit=$limit&after=" + Uri.encode(after)))
        page.optJSONArray("files")?.objects().orEmpty().forEach { files[it.optString("name")] = it }
        after = page.optString("next")
    } while (after.isNotEmpty() && files.size < count)
    return Listing(files.values.toList(), after.isNotEmpty())
}

@Composable
fun FolderScreen(core: Core, screen: Screen, nav: Nav) {
    val id = screen.arg
    val chrome = LocalChrome.current
    var menu by remember { mutableStateOf(false) }
    var removing by rememberSaveable { mutableStateOf(false) }
    var sharing by rememberSaveable { mutableStateOf(false) }
    var unsharing by rememberSaveable { mutableStateOf<String?>(null) }
    var asked by rememberSaveable { mutableIntStateOf(100) }
    var askedAlone by rememberSaveable { mutableIntStateOf(100) }
    val f = polled(chrome.acted) { JSONObject(core.api("GET", "/folders/$id")) }
    // Changes with the files, here or on the devices that share the folder:
    // where each one is kept, and the lists, are then read again.
    val mark = f?.let { listOf(it.optLong("sequence"), it.optString("lastPull"), it.optJSONArray("devices").strings()) }
    val backup = reread(mark = mark) { JSONObject(core.api("GET", "/folders/$id/backup")) }
    val hasAlone = (backup?.optInt("nowhere") ?: 0) > 0
    val alone = reread(hasAlone, askedAlone, mark = backup) {
        if (hasAlone) listFiles(core, id, "sort=recent&only=nowhere", askedAlone) else Listing(emptyList(), false)
    }
    val recent = reread(asked, mark = mark) { listFiles(core, id, "sort=recent", asked) }
    val conflicts = polled(chrome.acted, every = 5000) { JSONArray(core.api("GET", "/folders/$id/conflicts")).objects() }
    val devices = polled(every = 5000) { JSONArray(core.api("GET", "/devices")).objects() }
    val paused = f?.optBoolean("paused") == true
    Page(
        f?.optString("label")?.ifEmpty { id } ?: id,
        onBack = nav::back,
        actions = {
            // The core refuses both this and the deletions below while the folder is suspended.
            IconButton(enabled = !paused, onClick = {
                chrome.act(said = { chrome.text(R.string.rescan_requested) }) { core.api("POST", "/folders/$id/rescan") }
            }) { Icon(Glyphs.Sync, stringResource(R.string.rescan)) }
            Box {
                IconButton(onClick = { menu = true }) { Icon(Glyphs.More, stringResource(R.string.more_actions)) }
                DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                    DropdownMenuItem(
                        text = { Text(stringResource(if (paused) R.string.folder_resume else R.string.folder_pause)) },
                        leadingIcon = { Icon(if (paused) Glyphs.Sync else Glyphs.Pause, null) },
                        onClick = {
                            menu = false
                            chrome.act {
                                core.api("POST", "/folders/$id/" + if (paused) "resume" else "pause")
                            }
                        },
                    )
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.folder_remove)) },
                        leadingIcon = { Icon(Glyphs.Close, null) },
                        onClick = { menu = false; removing = true },
                    )
                }
            }
        },
    ) { padding ->
        LazyColumn(Modifier.fillMaxSize(), contentPadding = padding.page(), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            if (f == null) return@LazyColumn
            item {
                Group {
                    val tone = folderTone(f)
                    Item(
                        folderState(f).replaceFirstChar { it.uppercase() },
                        listOf(label("type_", f.optString("type")).replaceFirstChar { it.uppercase() }, prettyPath(f.optString("path")))
                            .joinToString("\n"),
                        icon = { Badge(tone.glyph(), tone) },
                    )
                    val error = f.optString("error")
                    if (error.isNotEmpty()) Note(error, MaterialTheme.colorScheme.error)
                    val local = f.optInt("receiveOnlyChanges")
                    if (local > 0) Note(pluralStringResource(R.plurals.local_changes, local, local))
                    val held = f.optInt("heldFiles")
                    if (held > 0) {
                        val limitSize = f.optLong("sizeLimit")
                        Note(
                            if (limitSize > 0) pluralStringResource(R.plurals.held_files, held, held, size(limitSize))
                            else pluralStringResource(R.plurals.held_files_peer, held, held),
                            Tone.ATTENTION.color(),
                        )
                    }
                }
            }
            if (devices != null) {
                item {
                    Group(stringResource(R.string.folder_shared_with)) {
                        val shared = f.optJSONArray("devices").strings()
                        if (shared.isEmpty()) Note(stringResource(R.string.folder_shared_none))
                        shared.forEach { sid ->
                            val d = devices.firstOrNull { it.optString("id") == sid }
                            val remove = @Composable {
                                IconButton(onClick = { unsharing = sid }) { Icon(Glyphs.Close, stringResource(R.string.unshare)) }
                            }
                            if (d != null) DeviceItem(d, onClick = { nav.open("device/$sid") }, trailing = remove)
                            else Item(sid.take(7), stringResource(R.string.unknown_device).replaceFirstChar { it.uppercase() },
                                icon = { Badge(Glyphs.Devices, Tone.IDLE) }, trailing = remove)
                        }
                        if (devices.any { it.optString("id") !in shared }) {
                            Item(stringResource(R.string.share_with_device), icon = { Badge(Glyphs.Add, Tone.IDLE) }, onClick = { sharing = true })
                        }
                    }
                }
            }
            val deletions = f.optInt("pendingDeletions")
            if (deletions > 0) {
                item {
                    Group(label("problem_", "mass-deletion")) {
                        Note(pluralStringResource(R.plurals.folder_deletions, deletions, deletions))
                        Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp), horizontalArrangement = Arrangement.End) {
                            // With the number shown: more may have come since.
                            TextButton(enabled = !paused, onClick = {
                                chrome.act { core.api("POST", "/folders/$id/confirm-deletions", JSONObject().put("count", deletions)) }
                            }) { Text(stringResource(R.string.folder_deletions_confirm)) }
                        }
                    }
                }
            }
            if (!conflicts.isNullOrEmpty()) {
                item { SectionTitle(stringResource(R.string.conflicts_title)) }
                conflicts.forEach { c ->
                    item {
                        ConflictCard(c) { keep, said ->
                            chrome.act(said = { chrome.text(said, it.optString("kept")) }) {
                                JSONObject(core.api("POST", "/conflicts/resolve", JSONObject()
                                    .put("folder", id).put("name", c.optString("name")).put("keep", keep)))
                            }
                        }
                    }
                }
            }
            val errors = f.optJSONArray("errors")?.objects().orEmpty()
            if (errors.isNotEmpty()) {
                item {
                    Group(stringResource(R.string.errors_title)) {
                        errors.forEach { e ->
                            Item(
                                e.optString("name"),
                                listOfNotNull(e.optString("message"), ago(e.optString("time"))).joinToString(" · "),
                                supportingColor = MaterialTheme.colorScheme.error,
                            )
                        }
                    }
                }
            }
            if (backup != null) item { Backup(backup) }
            if (f.optString("type") != "vault") {
                // Its key keeps its choices open when something comes above it.
                item(key = "network") {
                    Group {
                        NetworkPolicyItem(f.optString("network") == "wifi-only", f.optLong("mobileMaxFileSize")) { w, m ->
                            chrome.act {
                                core.api("POST", "/folders/$id/network", JSONObject()
                                    .put("network", if (w) "wifi-only" else "any").put("mobileMaxFileSize", m))
                            }
                        }
                    }
                }
            }
            item {
                Group {
                    Note(stringResource(R.string.folder_remove_note))
                    Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp), horizontalArrangement = Arrangement.End) {
                        TextButton(
                            onClick = { removing = true },
                            colors = ButtonDefaults.textButtonColors(contentColor = MaterialTheme.colorScheme.error),
                        ) { Text(stringResource(R.string.folder_remove)) }
                    }
                }
            }
            files(R.string.files_alone, alone) { askedAlone += 100 }
            val above = alone?.files.orEmpty().mapTo(HashSet()) { it.optString("name") }
            files(R.string.files_recent, recent?.let { l -> Listing(l.files.filter { it.optString("name") !in above }, l.more) }) { asked += 100 }
        }
    }
    unsharing?.let { sid ->
        val who = deviceName(devices?.firstOrNull { it.optString("id") == sid }, sid)
        val title = f?.let { folderTitle(it) } ?: id
        ConfirmDialog(
            stringResource(R.string.unshare_title, title, who),
            stringResource(R.string.unshare_text, who),
            stringResource(R.string.unshare_confirm),
            onConfirm = {
                chrome.act(said = { chrome.text(R.string.unshared_done, title, who) }) { core.api("DELETE", "/folders/$id/devices/$sid") }
            },
            onDismiss = { unsharing = null },
        )
    }
    if (sharing && f != null && devices != null) {
        val shared = f.optJSONArray("devices").strings()
        val title = folderTitle(f)
        PickDialog(stringResource(R.string.share_pick_folder_title, title), onDismiss = { sharing = false }) {
            devices.filter { it.optString("id") !in shared }.forEach { d ->
                DeviceItem(d, onClick = {
                    sharing = false
                    chrome.act(said = { chrome.text(R.string.shared_done, title, deviceName(d)) }) {
                        core.api("POST", "/folders/$id/devices", JSONObject().put("device", d.optString("id")))
                    }
                })
            }
        }
    }
    if (removing) {
        ConfirmDialog(
            stringResource(R.string.folder_remove_title),
            stringResource(R.string.folder_remove_text),
            stringResource(R.string.folder_remove_confirm),
            onConfirm = { chrome.act(then = { nav.leave(screen) }) { core.api("DELETE", "/folders/$id") } },
            onDismiss = { removing = false },
        )
    }
}

/** Where the folder's files are kept besides this phone, as one bar and its legend. */
@Composable
private fun Backup(b: JSONObject) {
    val total = b.optInt("files")
    val trusted = b.optInt("onTrusted")
    val nodes = b.optInt("onNodesOnly")
    val nowhere = b.optInt("nowhere")
    val good = MaterialTheme.colorScheme.primary
    val mid = MaterialTheme.colorScheme.tertiary
    val bad = MaterialTheme.colorScheme.error
    val track = MaterialTheme.colorScheme.surfaceContainerHighest
    Group(stringResource(R.string.backup_title)) {
        Column(Modifier.padding(horizontal = 16.dp, vertical = 8.dp), verticalArrangement = Arrangement.spacedBy(10.dp)) {
            Text(
                pluralStringResource(
                    if (nowhere == 0 && total > 0) R.plurals.backup_all else R.plurals.backup_files,
                    total, total, size(b.optLong("bytes")),
                ),
                style = MaterialTheme.typography.bodyLarge,
            )
            Canvas(Modifier.fillMaxWidth().height(10.dp).clip(RoundedCornerShape(5.dp))) {
                drawRect(track)
                if (total > 0) {
                    var x = 0f
                    for ((n, color) in listOf(trusted to good, nodes to mid, nowhere to bad)) {
                        val w = size.width * n / total
                        drawRect(color, Offset(x, 0f), Size(w, size.height))
                        x += w
                    }
                }
            }
            Legend(good, pluralStringResource(R.plurals.backup_trusted, trusted, trusted))
            if (nodes > 0) Legend(mid, pluralStringResource(R.plurals.backup_nodes_only, nodes, nodes))
            if (nowhere > 0) Legend(bad, pluralStringResource(R.plurals.backup_nowhere, nowhere, nowhere, size(b.optLong("nowhereBytes"))))
        }
    }
}

@Composable
private fun Legend(color: Color, text: String) {
    Row(verticalAlignment = Alignment.CenterVertically) {
        Canvas(Modifier.size(10.dp).clip(CircleShape)) { drawRect(color) }
        Spacer(Modifier.size(10.dp))
        Text(text, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

/**
 * A conflict copy and the file it conflicts with, and the choices. [onKeep]
 * gets the one made and the message that says what came of it.
 */
@Composable
private fun ConflictCard(c: JSONObject, onKeep: (keep: String, said: Int) -> Unit) {
    val unknown = stringResource(R.string.unknown_device)
    val here = c.optBoolean("originalExists")
    // Deleted since: the copy is the only version left, nothing to choose. If
    // not, a file that is not here is still to come from another device.
    val gone = c.optBoolean("originalGone")
    Group {
        Item(
            c.optString("original"),
            stringResource(
                when {
                    here -> R.string.conflict_text
                    gone -> R.string.conflict_text_alone
                    else -> R.string.conflict_text_to_come
                }
            ),
            icon = { Badge(Glyphs.Warning, Tone.BAD) },
        )
        Column(Modifier.padding(horizontal = 16.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
            if (here) {
                Text(
                    stringResource(R.string.conflict_original, size(c.optLong("originalSize")),
                        date(c.optString("originalModified")), c.optString("originalBy").ifEmpty { unknown }),
                    style = MaterialTheme.typography.bodyMedium,
                )
            }
            Text(
                stringResource(R.string.conflict_copy, size(c.optLong("size")), date(c.optString("modified")),
                    c.optString("by").ifEmpty { unknown }),
                style = MaterialTheme.typography.bodyMedium,
            )
        }
        Row(Modifier.fillMaxWidth().padding(horizontal = 8.dp), horizontalArrangement = Arrangement.End) {
            if (here) {
                TextButton(onClick = { onKeep("original", R.string.kept_original) }) { Text(stringResource(R.string.keep_original)) }
                TextButton(onClick = { onKeep("conflict", R.string.kept_conflict) }) { Text(stringResource(R.string.keep_conflict)) }
            }
            if (gone) {
                TextButton(onClick = { onKeep("conflict", R.string.kept_alone) }) { Text(stringResource(R.string.keep_alone)) }
            } else {
                TextButton(onClick = { onKeep("both", R.string.kept_both) }) { Text(stringResource(R.string.keep_both)) }
            }
        }
    }
}

/** A titled list of files, laid out in pieces as they come on the screen; [onMore] asks for more of them. */
private fun LazyListScope.files(title: Int, list: Listing?, onMore: () -> Unit) {
    if (list == null || list.files.isEmpty()) return
    item { SectionTitle(stringResource(title)) }
    items(list.files.chunked(50)) { part -> Group { part.forEach { FileItem(it) } } }
    if (list.more) item { TextButton(onClick = onMore, Modifier.fillMaxWidth()) { Text(stringResource(R.string.more)) } }
}

/** A file with « sauvegardée sur N appareils », untrusted nodes apart (SPEC.md §10), and its date. */
@Composable
private fun FileItem(file: JSONObject) {
    val trusted = file.optJSONArray("trusted")?.length() ?: 0
    val nodes = file.optJSONArray("untrusted")?.length() ?: 0
    val total = trusted + nodes
    val text = when {
        total == 0 -> stringResource(R.string.saved_nowhere)
        nodes == 0 -> pluralStringResource(R.plurals.saved_on, total, total)
        else -> pluralStringResource(R.plurals.saved_on, total, total) + " " +
            pluralStringResource(R.plurals.saved_nodes, nodes, nodes)
    }
    Item(
        file.optString("name"),
        listOfNotNull(text, ago(file.optString("modified"))).joinToString(" · "),
        supportingColor = if (total == 0) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
    )
}
