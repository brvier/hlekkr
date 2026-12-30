package fr.rvier.hlekkr.ui

import android.content.Context
import android.os.Environment
import android.os.storage.StorageManager
import androidx.activity.compose.BackHandler
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.core.mobile.Mobile
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import java.io.File
import java.text.Collator

/** A storage the phone offers: internal storage, an SD card, a USB key. */
private class Volume(val path: String, val name: String)

private fun volumes(ctx: Context): List<Volume> =
    ctx.getSystemService(StorageManager::class.java).storageVolumes.mapNotNull { v ->
        v.directory?.let { Volume(it.path, v.getDescription(ctx)) }
    }.ifEmpty { listOf(Volume(Environment.getExternalStorageDirectory().path, "")) }

/** The folders inside [dir], by name as people sort them; null when it cannot be read. */
private fun folders(dir: String): List<File>? {
    val collator = Collator.getInstance()
    return File(dir).listFiles()
        ?.filter { it.isDirectory && !it.name.startsWith(".") }
        ?.sortedWith { a, b -> collator.compare(a.name, b.name) }
}

/** A name for a new folder: one level, that the phone's storage accepts as it is. */
private fun validName(name: String): Boolean =
    name.isNotBlank() && Mobile.storageName(name.trim()) == name.trim()

/** A path from the top, where every name is one the phone's storage accepts. */
private fun validPath(path: String): Boolean =
    File(path.trim()).isAbsolute && path.trim().split('/').filter { it.isNotEmpty() }.all(::validName)

/**
 * Picks where a folder goes, the way a file manager shows the phone's
 * storage: the folders inside the current one, a way up, a new folder.
 *
 * Not the system's picker: it gives a document address and not a path, which
 * the core needs (SPEC.md §10), and it refuses the storage's root and
 * Download. Reading the folders needs the access to all files, which the app
 * asks for anyway for a folder in shared storage.
 *
 * [start] is the place chosen so far: the picker opens on it, or on the
 * nearest folder above it that exists. [suggested] is the name a new folder
 * gets by default. A new folder is not created here: the core creates it
 * when the folder is added.
 */
@Composable
fun FolderPicker(start: String, suggested: String, onPick: (String) -> Unit, onDismiss: () -> Unit) {
    val ctx = LocalContext.current
    val volumes = remember { volumes(ctx) }
    val allFiles = polled(every = 1500) { Environment.isExternalStorageManager() }
    fun volumeOf(path: String) = volumes.firstOrNull { path == it.path || path.startsWith(it.path + "/") }
    // null: the list of storages, when there are several.
    var dir by rememberSaveable {
        mutableStateOf<String?>(
            generateSequence(File(start.trim()).takeIf { it.isAbsolute }) { it.parentFile }
                .firstOrNull { it.isDirectory && volumeOf(it.path) != null }?.path
                ?: volumes.first().path,
        )
    }
    var naming by rememberSaveable { mutableStateOf(false) }
    var typing by rememberSaveable { mutableStateOf(false) }
    val here = dir
    val volume = here?.let(::volumeOf)
    // Up goes to the folder above; from the top of a storage, to the list of
    // storages if there are several; from the top of the only one, nowhere.
    val top = here == null || here == volume?.path
    val canGoUp = here != null && (!top || volumes.size > 1)
    val goUp = { dir = if (top) null else File(here).parent }
    BackHandler { if (canGoUp) goUp() else onDismiss() }
    val content by produceState<List<File>?>(emptyList(), here, allFiles) {
        value = if (here == null) emptyList() else withContext(Dispatchers.IO) { folders(here) }
    }

    Page(stringResource(R.string.picker_title), onBack = onDismiss) { padding ->
        Column(Modifier.fillMaxSize().padding(padding)) {
            Column(
                Modifier.weight(1f).fillMaxWidth().verticalScroll(rememberScrollState()).padding(16.dp),
                verticalArrangement = Arrangement.spacedBy(16.dp),
            ) {
                Group {
                    Item(
                        if (here == null) stringResource(R.string.picker_storages) else prettyPath(here),
                        volume?.takeIf { it.path != Environment.getExternalStorageDirectory().path }?.name,
                        icon = { Badge(Glyphs.Folder, Tone.IDLE) },
                        trailing = { TextButton(onClick = { typing = true }) { Text(stringResource(R.string.picker_type)) } },
                    )
                }
                if (allFiles == false) Permissions(compact = true, only = setOf("files"))
                Group {
                    if (canGoUp) {
                        Item(stringResource(R.string.picker_up), onClick = goUp, icon = { Icon(Glyphs.Back, null) }, trailing = {})
                    }
                    if (here == null) {
                        volumes.forEach { v -> Item(v.name, onClick = { dir = v.path }, icon = { Icon(Glyphs.Folder, null) }) }
                    } else {
                        val list = content
                        when {
                            list == null -> Note(stringResource(R.string.picker_unreadable))
                            list.isEmpty() -> Note(stringResource(R.string.picker_empty))
                            else -> list.forEach { f -> Item(f.name, onClick = { dir = f.path }, icon = { Icon(Glyphs.Folder, null) }) }
                        }
                    }
                }
            }
            if (here != null) {
                HorizontalDivider()
                Column(Modifier.fillMaxWidth().padding(16.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Button(onClick = { onPick(here) }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.picker_use)) }
                    OutlinedButton(onClick = { naming = true }, Modifier.fillMaxWidth()) { Text(stringResource(R.string.picker_new)) }
                }
            }
        }
    }

    if (naming && here != null) {
        TextDialog(
            stringResource(R.string.picker_new_title, prettyPath(here)),
            stringResource(R.string.folder_label),
            Mobile.storageName(suggested.trim()),
            ::validName,
            stringResource(R.string.picker_new_refused),
            onDone = { onPick(File(here, it.trim()).path) },
            onDismiss = { naming = false },
        )
    }
    if (typing) {
        TextDialog(
            stringResource(R.string.picker_type_title),
            stringResource(R.string.picker_path),
            here.orEmpty(),
            ::validPath,
            stringResource(R.string.picker_type_refused),
            onDone = { onPick(File(it.trim()).path) },
            onDismiss = { typing = false },
        )
    }
}

/** One line to type, then "Choose"; [refused] says what is expected when it is not [valid]. */
@Composable
private fun TextDialog(
    title: String,
    label: String,
    initial: String,
    valid: (String) -> Boolean,
    refused: String,
    onDone: (String) -> Unit,
    onDismiss: () -> Unit,
) {
    var text by rememberSaveable { mutableStateOf(initial) }
    val wrong = text.isNotBlank() && !valid(text)
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(title) },
        text = {
            OutlinedTextField(
                text, { text = it }, Modifier.fillMaxWidth(), label = { Text(label) }, singleLine = true, isError = wrong,
                supportingText = if (wrong) { { Text(refused) } } else null,
            )
        },
        confirmButton = {
            TextButton(enabled = valid(text), onClick = { onDismiss(); onDone(text) }) { Text(stringResource(R.string.picker_choose)) }
        },
        dismissButton = { TextButton(onClick = onDismiss) { Text(stringResource(R.string.cancel)) } },
    )
}
