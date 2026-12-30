package fr.rvier.hlekkr.ui

import android.app.Activity
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.Typeface
import android.os.Bundle
import android.os.CancellationSignal
import android.os.ParcelFileDescriptor
import android.print.PageRange
import android.print.PrintAttributes
import android.print.PrintDocumentAdapter
import android.print.PrintDocumentInfo
import android.print.PrintManager
import android.print.pdf.PrintedPdfDocument
import android.text.StaticLayout
import android.text.TextPaint
import fr.rvier.hlekkr.CoreHolder
import fr.rvier.hlekkr.R
import java.io.IOException

/** Prints a recovery sheet through Android's own dialog, which also makes a PDF file. */
fun printSheet(activity: Activity, sheet: Sheet) {
    val title = activity.getString(R.string.sheet_title)
    activity.getSystemService(PrintManager::class.java)?.print(title, SheetDocument(activity, title, sheet), null)
}

/** Something drawn on the page at the given place, never cut between two pages. */
private class Piece(val height: Float, val draw: Canvas.(x: Float, y: Float) -> Unit)

/**
 * The printed sheet: what it is for, the QR code, and the text to type back
 * if the code cannot be read, on as many pages as the paper asks for. Sizes
 * are in points (1/72 inch).
 */
private class SheetDocument(private val activity: Activity, private val title: String, private val sheet: Sheet) :
    PrintDocumentAdapter() {
    private lateinit var paper: PrintAttributes
    private var pages = emptyList<List<Piece>>()

    override fun onLayout(
        before: PrintAttributes?, now: PrintAttributes, cancel: CancellationSignal?, callback: LayoutResultCallback, extras: Bundle?,
    ) {
        paper = now
        val size = now.mediaSize ?: PrintAttributes.MediaSize.ISO_A4
        val width = size.widthMils * 72 / 1000f - 2 * MARGIN
        val height = size.heightMils * 72 / 1000f - 2 * MARGIN - FOOTER
        pages = paginate(parts(width), height)
        callback.onLayoutFinished(
            PrintDocumentInfo.Builder("$title.pdf").setContentType(PrintDocumentInfo.CONTENT_TYPE_DOCUMENT).setPageCount(pages.size).build(),
            before != now,
        )
    }

    override fun onWrite(
        ranges: Array<out PageRange>?, destination: ParcelFileDescriptor, cancel: CancellationSignal?, callback: WriteResultCallback,
    ) {
        val pdf = PrintedPdfDocument(activity, paper)
        try {
            pages.forEachIndexed { i, pieces ->
                val page = pdf.startPage(i)
                var y = MARGIN
                for (p in pieces) {
                    p.draw(page.canvas, MARGIN, y)
                    y += p.height
                }
                // It ends with a character that no sheet has: some viewers copy
                // several pages without a break between two of them.
                page.canvas.drawText(
                    activity.getString(R.string.sheet_page, title, i + 1, pages.size),
                    MARGIN, page.info.pageHeight - MARGIN, paint(9f),
                )
                pdf.finishPage(page)
            }
            ParcelFileDescriptor.AutoCloseOutputStream(destination).use(pdf::writeTo)
            callback.onWriteFinished(arrayOf(PageRange.ALL_PAGES))
        } catch (e: IOException) {
            callback.onWriteFailed(e.message)
        } finally {
            pdf.close()
        }
    }

    /** What the sheet is made of, from top to bottom; the lines to type back are one part. */
    private fun parts(width: Float): List<List<Piece>> {
        val mono = paint(10f, Typeface.MONOSPACE)
        // Groups of six and a space, eight at most, as the command line prints them.
        val groups = (width / mono.measureText("0000000")).toInt().coerceIn(1, 8)
        val above = listOf(
            paragraph(title, paint(18f, Typeface.DEFAULT_BOLD), width),
            paragraph(activity.getString(R.string.sheet_printed_about, sheet.created, sheet.folders.joinToString(", "),
                sheet.nodes.joinToString(", ")), paint(10f), width),
            paragraph(activity.getString(R.string.sheet_printed_use, CoreHolder.brand.optString("displayName"),
                CoreHolder.brand.optString("cli")), paint(10f), width),
        ) + listOfNotNull(sheet.qr?.let { qr(it.strings(), width) })
        return above.map { listOf(it) } + listOf(sheet.lines(groups).map { line ->
            Piece(14f) { x, y -> drawText(line, x, y + 10f, mono) }
        })
    }

    private fun paint(size: Float, face: Typeface = Typeface.DEFAULT) = TextPaint(Paint.ANTI_ALIAS_FLAG).apply {
        color = Color.BLACK
        textSize = size
        typeface = face
    }

    private fun paragraph(text: String, paint: TextPaint, width: Float): Piece {
        val layout = StaticLayout.Builder.obtain(text, 0, text.length, paint, width.toInt()).build()
        return Piece(layout.height + 10f) { x, y ->
            save()
            translate(x, y)
            layout.draw(this)
            restore()
        }
    }

    /** The quiet zone readers need is part of the rows. */
    private fun qr(rows: List<String>, width: Float): Piece {
        val side = minOf(width, 340f)
        val cell = side / rows.size
        val black = Paint().apply { color = Color.BLACK }
        return Piece(side + 10f) { x, y ->
            val left = x + (width - side) / 2
            rows.forEachIndexed { r, row ->
                row.forEachIndexed { c, dot ->
                    if (dot == '1') drawRect(left + c * cell, y + r * cell, left + (c + 1) * cell, y + (r + 1) * cell, black)
                }
            }
        }
    }

    /**
     * A part goes to the next page when all of it has room there and not here:
     * the lines to type back are cut in two only when one page is too short.
     */
    private fun paginate(parts: List<List<Piece>>, height: Float): List<List<Piece>> {
        val out = mutableListOf(mutableListOf<Piece>())
        var used = 0f
        fun room(needed: Float) {
            if (used + needed > height && out.last().isNotEmpty()) {
                out += mutableListOf<Piece>()
                used = 0f
            }
        }
        for (part in parts) {
            val whole = part.map { it.height }.sum()
            if (whole <= height) room(whole)
            for (p in part) {
                room(p.height)
                out.last() += p
                used += p.height
            }
        }
        return out
    }

    private companion object {
        const val MARGIN = 54f
        const val FOOTER = 24f
    }
}
