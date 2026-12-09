function shquote(s,    r) {
	r = s
	gsub(/'/, "'\\''", r)
	return "'" r "'"
}

function trim(s) {
	gsub(/^[ \t\v\f\r\n]+|[ \t\v\f\r\n]+$/, "", s)
	return s
}

function trimLeft(s) {
	sub(/^[ \t\v\f\r]+/, "", s)
	return s
}

function provNorm(s) {
	gsub(/\342\200\231/, "'", s)
	gsub(/\342\200\230/, "'", s)
	return tolower(s)
}

function containsAny(s, needles, n,    i) {
	for (i = 1; i <= n; i++) {
		if (index(s, needles[i]) > 0) return 1
	}
	return 0
}

function attributesToOwner(row,    n, i) {
	n = provNorm(row)
	if (containsAny(n, explicitOwner, nExplicitOwner)) return 1
	if (containsAny(n, marked, nMarked)) return 0
	for (i = 1; i <= nExempt; i++) {
		gsub(exempt[i], "", n)
	}
	return (index(n, "ruled") > 0 || index(n, "owner") > 0)
}

function hasCurlyQuote(s,    n, lines, i, ln, pos, closePos, rest) {
	n = split(s, lines, "\n")
	for (i = 1; i <= n; i++) {
		ln = lines[i]
		while ((pos = index(ln, "\342\200\234")) > 0) {
			rest = substr(ln, pos + 3)
			closePos = index(rest, "\342\200\235")
			if (closePos > 1) return 1
			if (closePos == 0) break
			ln = substr(rest, 4)
		}
	}
	return 0
}

function hasQuoteAndDate(s) {
	return ((s ~ /"[^"\n]+"/) || hasCurlyQuote(s)) && (s ~ /\<[0-9]{4}-[0-9]{2}-[0-9]{2}\>/)
}

function isIDWordChar(c) {
	return (c ~ /^[A-Za-z0-9_-]$/)
}

function idInCell(cell, id,    start, idx, pos, leftOK, rightOK, clen, ilen) {
	if (id == "") return 1
	clen = length(cell)
	ilen = length(id)
	start = 1
	while (start <= clen - ilen + 1) {
		idx = index(substr(cell, start), id)
		if (idx == 0) return 0
		pos = start + idx - 1
		leftOK = (pos == 1) || !isIDWordChar(substr(cell, pos - 1, 1))
		rightOK = (pos + ilen > clen) || !isIDWordChar(substr(cell, pos + ilen, 1))
		if (leftOK && rightOK) return 1
		start = pos + 1
	}
	return 0
}

function isExcludedPath(p,    parts, n, i) {
	n = split(p, parts, "/")
	for (i = 1; i <= n; i++) {
		if (parts[i] == ".forks" || parts[i] == "node_modules" || parts[i] == ".yolo") return 1
	}
	return 0
}

function readBatchBlob(cmd, lines, pi,    hdr, flds, size, bytesRead, line, n, dummy) {
	if ((cmd |& getline hdr) <= 0) return -1
	if (hdr ~ / missing$/) return 0
	split(hdr, flds, " ")
	if (flds[2] != "blob") {
		if (flds[3] ~ /^[0-9]+$/) {
			size = flds[3] + 0
			bytesRead = 0
			while (bytesRead < size && (cmd |& getline line) > 0) {
				bytesRead += length(line) + 1
			}
			if (bytesRead == size) (cmd |& getline dummy)
		}
		return 0
	}
	size = flds[3] + 0
	if (size == 0) {
		cmd |& getline dummy
		return 0
	}
	n = 0
	bytesRead = 0
	while (bytesRead < size && (cmd |& getline line) > 0) {
		bytesRead += length(line) + 1
		sub(/\r$/, "", line)
		n++
		lines[pi, n] = line
	}
	if (bytesRead == size) {
		cmd |& getline dummy
	}
	return n
}

function computeFencedMask(lines, n, inside,    i, fenced, trimmed) {
	fenced = 0
	for (i = 1; i <= n; i++) {
		inside[i] = fenced
		trimmed = trimLeft(lines[i])
		if (substr(trimmed, 1, 3) == "```" || substr(trimmed, 1, 3) == "~~~") {
			fenced = !fenced
		}
	}
}

function extractLedgerRows(lines, n, inside, rowNum, rowText, rowFirst,    i, inLedger, l, t, inner, cells, nc, joined, j) {
	inLedger = 0
	nr = 0
	for (i = 1; i <= n; i++) {
		if (inside[i]) continue
		l = lines[i]
		if (substr(l, 1, 3) == "## ") {
			inLedger = (trim(substr(l, 4)) == "Decision Ledger")
			continue
		}
		if (!inLedger) continue
		t = trim(l)
		if (substr(t, 1, 1) != "|") continue
		inner = t
		gsub(/^\|+|\|+$/, "", inner)
		nc = split(inner, cells, "|")
		joined = ""
		for (j = 1; j <= nc; j++) joined = joined cells[j]
		gsub(/[ :-]/, "", joined)
		if (joined == "") continue
		nr++
		rowNum[nr] = i
		rowText[nr] = t
		rowFirst[nr] = trim(cells[1])
	}
	return nr
}

function parseQuestions(lines, n, inside, qPresent, qAnswered, qAnswer,    i, k, ns, sId, sLine, m, endLine, answerAt, rest, parts, np, c, joined, l) {
	delete qPresent
	delete qAnswered
	delete qAnswer
	ns = 0
	for (i = 1; i <= n; i++) {
		if (inside[i]) continue
		if (match(lines[i], /<!--[[:space:]]*vantage:[[:space:]]*(question|oq)\>[^>]*[[:space:]]id=["']?([A-Za-z0-9_.-]+)/, m)) {
			ns++
			sId[ns] = m[2]
			sLine[ns] = i
		}
	}
	for (k = 1; k <= ns; k++) {
		endLine = (k < ns) ? (sLine[k + 1] - 1) : n
		answerAt = 0
		for (i = sLine[k] + 1; i <= endLine; i++) {
			if (inside[i]) continue
			l = lines[i]
			if (substr(l, 1, 1) == "#" || (i > sLine[k] + 1 && l ~ /^[[:space:]]*[0-9]+\.[[:space:]]/)) {
				endLine = i - 1
				break
			}
			if (index(l, "**Answer:**") > 0 && answerAt == 0) {
				answerAt = i
			}
		}
		qPresent[sId[k]] = 1
		qAnswered[sId[k]] = 0
		qAnswer[sId[k]] = ""
		if (answerAt > 0) {
			np = 0
			rest = lines[answerAt]
			sub(/^.*\*\*Answer:\*\*/, "", rest)
			rest = trim(rest)
			if (rest != "") {
				np++
				parts[np] = rest
			}
			for (i = answerAt + 1; i <= endLine; i++) {
				c = trim(lines[i])
				sub(/^>+/, "", c)
				c = trim(c)
				if (c != "") {
					np++
					parts[np] = c
				}
			}
			joined = ""
			for (i = 1; i <= np; i++) {
				joined = (i == 1) ? parts[i] : (joined "\n" parts[i])
			}
			qAnswer[sId[k]] = joined
			qAnswered[sId[k]] = (joined != "" && index(joined, "_(empty") == 0)
		}
	}
}

BEGIN {
	explicitOwner[1] = "owner ruling"
	explicitOwner[2] = "owner's ruling"
	explicitOwner[3] = "ruled by the owner"
	nExplicitOwner = 3

	marked[1] = "designer's decision"
	marked[2] = "designer decision"
	marked[3] = "operator request"
	marked[4] = "withdrawn"
	marked[5] = "superseded"
	nMarked = 5

	exempt[1] = "the owner may overturn"
	exempt[2] = "awaits owner"
	nExempt = 2

	# 1. Discover changed docs/*.md paths and added line numbers in a single git diff
	diffCmd = shquote(GIT) " -c core.quotePath=false diff --unified=0 --no-renames --no-color " shquote(BASE) " " shquote(HEAD) " -- docs/"
	np = 0
	inHeader = 0
	isNewFile = 0
	wantPath = 0
	currentPath = ""
	lineNum = 0
	while ((diffCmd | getline dline) > 0) {
		if (substr(dline, 1, 11) == "diff --git ") {
			inHeader = 1
			isNewFile = 0
			wantPath = 0
			currentPath = ""
			lineNum = 0
		} else if (inHeader) {
			if (dline == "--- /dev/null") {
				isNewFile = 1
			} else if (dline == "+++ /dev/null") {
				wantPath = 0
			} else if (substr(dline, 1, 6) == "+++ b/") {
				cand = substr(dline, 7)
				if (substr(cand, 1, 5) == "docs/" && substr(cand, length(cand) - 2) == ".md" && !isExcludedPath(cand)) {
					wantPath = 1
					currentPath = cand
					if (!(cand in seenPath)) {
						seenPath[cand] = 1
						np++
						paths[np] = cand
						pathStatus[cand] = isNewFile ? "A" : "M"
					}
				} else {
					wantPath = 0
				}
			} else if (substr(dline, 1, 2) == "@@") {
				inHeader = 0
				if (wantPath && match(dline, /\+([0-9]+)/, hm)) {
					lineNum = hm[1] + 0
				} else {
					lineNum = 0
				}
			}
		} else if (substr(dline, 1, 2) == "@@") {
			if (wantPath && match(dline, /\+([0-9]+)/, hm)) {
				lineNum = hm[1] + 0
			} else {
				lineNum = 0
			}
		} else if (wantPath && substr(dline, 1, 1) == "+") {
			added[currentPath, lineNum] = 1
			lineNum++
		}
	}
	close(diffCmd)

	if (np == 0) {
		exit 0
	}

	# Sort paths lexicographically
	asort(paths)

	# 2. Batch-read all needed HEAD and BASE blobs in a single git cat-file --batch call
	batchCmd = shquote(GIT) " cat-file --batch"
	for (pi = 1; pi <= np; pi++) {
		p = paths[pi]
		print HEAD ":" p |& batchCmd
		if (pathStatus[p] != "A") {
			print BASE ":" p |& batchCmd
		}
	}
	close(batchCmd, "to")
	for (pi = 1; pi <= np; pi++) {
		p = paths[pi]
		hCount[pi] = readBatchBlob(batchCmd, hAllLines, pi)
		if (pathStatus[p] != "A") {
			bCount[pi] = readBatchBlob(batchCmd, bAllLines, pi)
		} else {
			bCount[pi] = 0
		}
	}
	close(batchCmd)

	# 3. Evaluate each path
	nf = 0
	for (pi = 1; pi <= np; pi++) {
		p = paths[pi]
		nh = hCount[pi]
		if (nh <= 0) continue
		delete hLines
		for (i = 1; i <= nh; i++) {
			hLines[i] = hAllLines[pi, i]
		}

		nb = bCount[pi]
		delete bLines
		for (i = 1; i <= nb; i++) {
			bLines[i] = bAllLines[pi, i]
		}

		delete hInside
		computeFencedMask(hLines, nh, hInside)

		delete rowNum
		delete rowText
		delete rowFirst
		nr = extractLedgerRows(hLines, nh, hInside, rowNum, rowText, rowFirst)

		# c2: owner-attributed ledger rows need a quotation and a date.
		designerRows = 0
		for (ri = 1; ri <= nr; ri++) {
			rn = provNorm(rowText[ri])
			if (index(rn, "designer's decision") > 0 || index(rn, "designer decision") > 0) {
				designerRows++
			}
			if (added[p, rowNum[ri]] && attributesToOwner(rowText[ri]) && !hasQuoteAndDate(rowText[ri])) {
				nf++
				findings[nf] = sprintf("%s:%d: decision ledger row attributes a decision to the owner without a quotation and an ISO date (D-PR1, D-PR3); quote the owner's words and date them, or mark the row designer's decision -- %s", p, rowNum[ri], rowText[ri])
			}
		}

		# c3: a question removed or answered needs a quoted, dated record in the head.
		delete bInside
		computeFencedMask(bLines, nb, bInside)
		parseQuestions(bLines, nb, bInside, bqPresent, bqAnswered, bqAnswer)
		parseQuestions(hLines, nh, hInside, hqPresent, hqAnswered, hqAnswer)

		delete qIds
		nq = 0
		for (qid in bqPresent) {
			nq++
			qIds[nq] = qid
		}
		asort(qIds)
		for (qi = 1; qi <= nq; qi++) {
			qid = qIds[qi]
			kept = (qid in hqPresent)
			closed = !kept || (!bqAnswered[qid] && hqAnswered[qid])
			if (!closed) continue
			ok = kept && hqAnswered[qid] && hasQuoteAndDate(hqAnswer[qid])
			for (ri = 1; ri <= nr; ri++) {
				if (!idInCell(rowFirst[ri], qid)) continue
				rn = provNorm(rowText[ri])
				if (hasQuoteAndDate(rowText[ri])) ok = 1
				if ((index(rn, "withdrawn") > 0 || index(rn, "superseded") > 0) && !containsAny(rn, explicitOwner, nExplicitOwner)) ok = 1
			}
			if (!ok) {
				nf++
				findings[nf] = sprintf("%s: %s: question closed or answered without a quotation and an ISO date in its Decision Ledger row or inline answer, and not marked withdrawn or superseded (OQ-PR22, D-PR3)", p, qid)
			}
		}

		# c4: designer's decisions are disclosed beside "Needs your ruling: None".
		if (designerRows == 0) continue
		fmEnd = 0
		if (nh > 0 && trim(hLines[1]) == "---") {
			for (i = 2; i <= nh; i++) {
				if (trim(hLines[i]) == "---") {
					fmEnd = i
					break
				}
			}
		}
		for (i = 1; i <= nh; i++) {
			if (!added[p, i]) continue
			l = hLines[i]
			if (fmEnd > 0 && i < fmEnd) {
				if (substr(l, 1, 6) == "title:" && tolower(l) ~ /\<rulings?\>/) {
					nf++
					findings[nf] = sprintf("%s:%d: title calls a document that holds designer's decisions a ruling (D-PR2, D-PR3) -- %s", p, i, trim(l))
				}
				continue
			}
			if (hInside[i]) continue
			if (substr(l, 1, 2) == "# " && tolower(l) ~ /\<rulings?\>/) {
				nf++
				findings[nf] = sprintf("%s:%d: heading calls a document that holds designer's decisions a ruling (D-PR2, D-PR3) -- %s", p, i, trim(l))
				continue
			}
			if (tolower(l) ~ /^[[:space:]]*\*\*needs your ruling:\*\*/) {
				rhs = l
				sub(/^[[:space:]]*\*\*[Nn][Ee][Ee][Dd][Ss][[:space:]]+[Yy][Oo][Uu][Rr][[:space:]]+[Rr][Uu][Ll][Ii][Nn][Gg]:\*\*[[:space:]]*/, "", rhs)
				if (tolower(trim(rhs)) ~ /^(none|nothing|no open questions)/) {
					n = provNorm(l)
					disclosed = (index(n, "designer's decision") > 0 || index(n, "designer decision") > 0) && (l ~ /[0-9]/ || tolower(l) ~ /\<(one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)\>/ || l ~ /\<D-[A-Za-z]+[0-9]/)
					if (!disclosed) {
						nf++
						findings[nf] = sprintf("%s:%d: \"Needs your ruling\" says none without disclosing the designer's decisions in the ledger (D-PR2, D-PR3); name them with a count or D- identifiers -- %s", p, i, trim(l))
					}
				}
			}
		}
	}

	if (nf > 0) {
		for (i = 1; i <= nf; i++) {
			print findings[i]
		}
		exit 1
	}
	exit 0
}
