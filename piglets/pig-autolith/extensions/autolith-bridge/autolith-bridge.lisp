;;;; autolith-bridge: run Autolith (https://autolith.rocks, by Lambda Symbolics) jobs and sessions from PiG.
;;;; Autolith is a separate program: on < 0.68.0 this extension calls `autolith run-job` and reads S-expression events;
;;;; on >= 0.68.0 it runs the scripted primary-session CLI (`autolith --permissions M` with the prompt on stdin).

(defpackage "autolith-bridge" (:use "COMMON-LISP"))
(in-package "autolith-bridge")

;;; Reading Autolith data: top-level forms, *READ-EVAL* NIL, never line by line (a string may hold newlines).

(defpackage "autolith-bridge-data" (:use "COMMON-LISP"))

(defun read-data-forms (text start)
  "The complete top-level forms of TEXT from index START, as data. (values forms end): END is where the next call should start;
a form still being written (end of text inside it) is left for that call."
  (let ((*read-eval* nil) (*package* (find-package "autolith-bridge-data")) (forms '()) (end start))
    (loop
      (multiple-value-bind (form next) (handler-case (read-from-string text nil '%eof :start end)
                                         (end-of-file () (return)))
        (when (eq form '%eof) (return))
        (push form forms)
        (setf end next)))
    (values (nreverse forms) end)))

(defun read-data-forms-resilient (text start)
  "Like READ-DATA-FORMS, returning (values forms end err).
On READER-ERROR, returns any already-parsed complete forms, END at the start of
the bad form, and the condition as ERR instead of discarding the batch."
  (let ((*read-eval* nil) (*package* (find-package "autolith-bridge-data")) (forms '()) (end start))
    (loop
      (multiple-value-bind (form next)
          (handler-case (read-from-string text nil '%eof :start end)
            (end-of-file () (return (values (nreverse forms) end nil)))
            (reader-error (e) (return (values (nreverse forms) end e))))
        (when (eq form '%eof) (return (values (nreverse forms) end nil)))
        (push form forms)
        (setf end next)))))

(defun slurp (path)
  (with-open-file (in path :if-does-not-exist nil :external-format :utf-8)
    (if in
        (let* ((text (make-string (file-length in))) (n (read-sequence text in))) (subseq text 0 n))
        "")))

(defun %utf8-complete-length (octets count)
  "Return the largest prefix length <= COUNT of OCTETS that ends on a complete UTF-8 codepoint boundary."
  (if (zerop count)
      0
      (let ((i (1- count)))
        ;; Walk back past trailing continuation bytes (10xxxxxx).
        (loop while (and (plusp i) (= (logand (aref octets i) #xC0) #x80))
              do (decf i))
        (let* ((lead (aref octets i))
               (needed (cond ((< lead #x80) 1)
                             ((= (logand lead #xE0) #xC0) 2)
                             ((= (logand lead #xF0) #xE0) 3)
                             ((= (logand lead #xF8) #xF0) 4)
                             (t 1))))
          (if (>= (- count i) needed) count i)))))

(defun slurp-from (path byte-offset)
  "Read UTF-8 text from PATH starting at BYTE-OFFSET.
Returns (values text new-byte-offset reset-p). If the file shrank below
BYTE-OFFSET, reads from byte 0 with RESET-P true. If the file does not exist
or has no new bytes, returns \"\", BYTE-OFFSET, NIL. Leaves any trailing partial
UTF-8 sequence unread for the next poll."
  (with-open-file (in path :if-does-not-exist nil :element-type '(unsigned-byte 8))
    (if (not in)
        (values "" byte-offset nil)
        (let* ((size (file-length in))
               (reset-p (< size byte-offset))
               (start (if reset-p 0 byte-offset)))
          (if (>= start size)
              (values "" start reset-p)
              (let* ((len (- size start))
                     (buf (make-array len :element-type '(unsigned-byte 8))))
                (file-position in start)
                (let* ((n (read-sequence buf in))
                       (valid (%utf8-complete-length buf n)))
                  (values (if (plusp valid)
                              (sb-ext:octets-to-string buf :external-format :utf-8 :end valid)
                              "")
                          (+ start valid)
                          reset-p))))))))
(defun label (x) (if (stringp x) x (string-downcase (princ-to-string x))))

;;; Run state, folded from the event stream.

(defstruct run
  (id "") (state "starting") (tool nil) (seq 0)
  (tools-started 0) (tools-finished 0) (tools-failed 0)
  (progress 0) (warnings 0) (omitted 0)
  (usage (make-hash-table :test 'equal))     ; job id -> (input-tokens output-tokens requests)
  (notes '()) (answer nil)                   ; a session's tool results and its final text
  (calls (make-hash-table :test 'equal))     ; tool call id -> :running or :done (Autolith reports a finished call twice)
  (started (get-internal-real-time)))

(defun run-seconds (run) (floor (- (get-internal-real-time) (run-started run)) internal-time-units-per-second))

(defun run-total (run index) (loop for v being the hash-values of (run-usage run) sum (nth index v)))

(defun apply-event (run event)
  "Fold one (:autolith-event :version 1 ... :kind K :data D) record into RUN. Other shapes and unknown kinds are ignored."
  (when (and (consp event) (eq (first event) :autolith-event) (eql (getf (rest event) :version) 1))
    (let ((data (getf (rest event) :data)))
      (setf (run-seq run) (max (run-seq run) (or (getf (rest event) :seq) 0)))
      (case (getf (rest event) :kind)
        (:run-started (setf (run-state run) "starting" (run-tool run) nil   ; a new run: Autolith's launcher runs a failed job once more on clean source
                            (run-tools-started run) 0 (run-tools-finished run) 0 (run-tools-failed run) 0 (run-progress run) 0
                            (run-warnings run) 0 (run-omitted run) 0)
         (clrhash (run-usage run)) (clrhash (run-calls run)))
        (:job-started (setf (run-state run) "running"))
        (:tool-started (setf (run-tool run) (label (getf data :tool-name)))
         (unless (gethash (getf data :call-id) (run-calls run))
           (setf (gethash (getf data :call-id) (run-calls run)) :running)
           (incf (run-tools-started run))))
        (:tool-finished (setf (run-tool run) nil)
         (unless (eq (gethash (getf data :call-id) (run-calls run)) :done)
           (setf (gethash (getf data :call-id) (run-calls run)) :done)
           (incf (run-tools-finished run))
           (unless (member (getf data :status) '(:succeeded :success)) (incf (run-tools-failed run)))))
        (:progress (incf (run-progress run)))
        (:usage (let ((total (or (gethash (getf data :job-id) (run-usage run)) (list 0 0 0))))   ; tokens of each request add up; the request count is already a running count
                  (setf (gethash (getf data :job-id) (run-usage run))
                        (list (+ (first total) (or (getf data :input-tokens) 0)) (+ (second total) (or (getf data :output-tokens) 0))
                              (max (third total) (or (getf data :provider-requests) 0))))))
        (:warning (incf (run-warnings run)))
        (:progress-omitted (incf (run-omitted run) (or (getf data :count) 0)))
        (:run-finished (setf (run-state run) (label (getf data :status)) (run-tool run) nil))))))

(defun widget-lines (run)
  (list (format nil "autolith ~A   ~A   ~Ds" (run-id run) (run-state run) (run-seconds run))
        (format nil "  tool ~A   tools ~D/~D~@[ (~D failed)~]   progress ~D   requests ~D   tokens ~D in ~D out"
                (or (run-tool run) "-") (run-tools-finished run) (run-tools-started run)
                (and (plusp (run-tools-failed run)) (run-tools-failed run))
                (run-progress run) (run-total run 2) (run-total run 0) (run-total run 1))))

(defvar *last-run* nil "The run the widget and status line describe.")

(defun show-status (ctx run)
  (pig:ctx-set-status ctx "autolith" (format nil "autolith: ~A~@[ ~A~] (~D tools)" (run-state run) (run-tool run) (run-tools-started run))))

(defun show (ctx run)
  (pig:ctx-set-widget ctx "autolith" (widget-lines run))
  (show-status ctx run))

(defun safe-show (ctx run)
  "Update the host widget and status for RUN, ignoring host-call errors (e.g. host-call-cancelled on Esc)."
  (handler-case (show ctx run)
    (pig:host-call-cancelled () nil)
    (error () nil)))

(defun %advance-past-malformed (text pos)
  "Return the index to resume after a malformed form starting at POS in TEXT.
If a newline appears after POS, advance just past it so later records can be read;
otherwise stay at POS (line may still be incomplete or trailing)."
  (let ((nl (position #\Newline text :start pos)))
    (if nl (1+ nl) pos)))

(defun file-poller (read-text apply &optional on-error)
  "A function that passes each new complete top-level form of the text READ-TEXT returns to APPLY."
  (let ((pos 0))
    (lambda ()
      (let ((text (funcall read-text)))
        (when (< (length text) pos) (setf pos 0))
        (loop
          (multiple-value-bind (forms end err) (read-data-forms-resilient text pos)
            (setf pos end)
            (dolist (form forms)
              (handler-case (funcall apply form)
                (error (e) (when on-error (funcall on-error e)))))
            (unless err (return))
            (when on-error (funcall on-error err))
            (let ((next (%advance-past-malformed text pos)))
              (when (= next pos) (return))
              (setf pos next))))))))

(defun incremental-file-poller (path apply &optional on-error)
  "Like FILE-POLLER, but reads PATH incrementally by byte offset instead of re-reading from byte 0 every poll.
Falls back to byte 0 if PATH is truncated/shrunk. On a malformed line, preserves already-parsed forms and stops
at the last complete newline rather than discarding the batch."
  (let ((byte-offset 0) (pending ""))
    (lambda ()
      (multiple-value-bind (chunk new-offset reset-p) (slurp-from path byte-offset)
        (setf byte-offset new-offset)
        (when reset-p (setf pending ""))
        (when (plusp (length chunk))
          (setf pending (if (zerop (length pending))
                            chunk
                            (concatenate 'string pending chunk))))
        (when (plusp (length pending))
          (let ((pos 0))
            (loop
              (multiple-value-bind (forms end err) (read-data-forms-resilient pending pos)
                (setf pos end)
                (dolist (form forms)
                  (handler-case (funcall apply form)
                    (error (e) (when on-error (funcall on-error e)))))
                (unless err (return))
                (when on-error (funcall on-error err))
                (let ((next (%advance-past-malformed pending pos)))
                  (when (= next pos) (return))
                  (setf pos next))))
            (setf pending (if (< pos (length pending))
                              (subseq pending pos)
                              ""))))))))

(defun spawn-watch (ctx run stop poll)
  "A thread that calls POLL, which folds new data into RUN, every quarter second and shows RUN, until (car STOP) is true; then once more."
  (sb-thread:make-thread
   (lambda ()
     (handler-case
         (let ((shown nil))
           (loop
             (let ((done (car stop)))
               (handler-case (funcall poll) (error () (incf (run-warnings run))))
               (let ((lines (widget-lines run)))
                 (unless (equal lines shown)
                   (setf shown lines)
                   (safe-show ctx run)))
               (when done (return))
               (sleep 0.25))))
       (error () nil)))
   :name "autolith-watch"))

;;; The job file and its result.

(defparameter *contract*
  '(:type :object
    :properties (("summary" (:type :string)) ("evidence" (:type :string)))
    :required ("summary" "evidence")
    :additional-properties nil))

(defun write-job (path id role prompt timeout)
  (with-open-file (out path :direction :output :if-exists :supersede :external-format :utf-8)
    (let ((*print-readably* nil) (*print-pretty* nil) (*package* (find-package "autolith-bridge-data")))   ; NIL must print unqualified: Autolith refuses package-qualified symbols
      (prin1 `(:autolith-job :version 1 :id ,id :role ,role :prompt ,prompt :input nil
               :output-contract ,*contract* :timeout-seconds ,timeout)
             out))))

(defun render-result (value)
  "Autolith tags a structured object (:object (\"key\" value) ...); show each member."
  (if (and (consp value) (eq (first value) :object))
      (format nil "~{~A~^~%~%~}" (loop for (key v) in (rest value) collect (format nil "~A:~%~A" key (render-result v))))
      (if (stringp value) value (let ((*print-pretty* nil)) (prin1-to-string value)))))

(defun tail (text n) (subseq text (max 0 (- (length text) n))))

;;; One job.

(defparameter *launcher*
  "set -m; events=$1; diag=$2; shift 2
\"$@\" >\"$events\" 2>\"$diag\" & pid=$!
trap 'kill -TERM -- -$pid 2>/dev/null; { sleep 4; kill -KILL -- -$pid 2>/dev/null; } & wait $pid; exit 143' TERM
wait $pid; exit $?"
  "Runs Autolith in its own process group and passes the host's SIGTERM (Esc) to the whole group. bash, because `set -m` gives the job its own group (dash refuses without a tty). Autolith's launcher is a bash script that
keeps its SBCL child and sandboxed shell commands running when it alone is signalled.")

(defun validate-temp-dir (exec)
  "Return the absolute temp directory path from mktemp EXEC, or signal an error before any cleanup can run."
  (let ((dir (string-right-trim '(#\Newline #\Return) (pig:exec-result-stdout exec))))
    (unless (and (zerop (pig:exec-result-exit-code exec))
                 (plusp (length dir))
                 (char= (char dir 0) #\/))
      (error "mktemp failed (exit ~D): ~A" (pig:exec-result-exit-code exec) (pig:exec-result-stderr exec)))
    dir))

(defun run-autolith-job-legacy (ctx prompt role timeout permissions)
  "Run an Autolith job via `autolith run-job` (< 0.68.0) and return the tool result. Cancelling the request (Esc) kills the process; the result file then says why."
  (let* ((dir (validate-temp-dir (pig:ctx-exec ctx "mktemp" :args '("-d" "-t" "autolith-bridge.XXXXXX"))))
         (id (format nil "pig-~(~36R~)" (random (expt 36 6) (make-random-state t))))
         (run (setf *last-run* (make-run :id id))) (stop (list nil))
         (events (concatenate 'string dir "/events.sexp")) (diag (concatenate 'string dir "/diagnostics.log"))
         (job (concatenate 'string dir "/job.sexp")) (out (concatenate 'string dir "/result.sexp"))
         (watcher nil))
    (unwind-protect
         (progn
           (write-job job id role prompt timeout)
          (setf watcher (spawn-watch ctx run stop (incremental-file-poller events (lambda (event) (apply-event run event)) (lambda (e) (declare (ignore e)) (incf (run-warnings run))))))
           ;; exec returns the output when the process ends, so the events go to a file and the watcher reads them as they come
          (let* ((exec (pig:ctx-exec ctx "bash"
                                     :args (append (list "-c" *launcher* "bash" events diag "autolith")
                                                   (run-job-args permissions job out))
                                     :timeout (* 1000 (+ timeout 60))))
                  (result (let ((forms (read-data-forms (slurp out) 0))) (first forms))))
             (setf (car stop) t)
             (sb-thread:join-thread watcher :default nil)
             (setf watcher nil)
             (outcome run exec result (slurp diag) (pig:ctx-cancelled-p ctx))))
      (unwind-protect
           (progn
             (setf (car stop) t)
             (when watcher (ignore-errors (sb-thread:join-thread watcher :default nil)))
             (when (member (run-state run) '("starting" "running") :test #'string=)   ; no :run-finished arrived: the process was killed
               (setf (run-state run) (if (ignore-errors (pig:ctx-cancelled-p ctx)) "cancelled" "stopped") (run-tool run) nil)
               (ignore-errors (pig:ctx-set-widget ctx "autolith" (widget-lines run)))))   ; a cancelled request can no longer set the status; :agent-end does
        (ignore-errors (sb-ext:delete-directory dir :recursive t))))))

(defun outcome (run exec result diag cancelled)
  (let* ((plist (rest result)) (status (getf plist :status)) (failure (getf plist :failure))
         (details (pig:obj "runId" (run-id run) "tools" (run-tools-started run) "requests" (run-total run 2)
                           "inputTokens" (run-total run 0) "outputTokens" (run-total run 1) "seconds" (run-seconds run))))
    (cond ((eq status :succeeded)
           (pig:tool-result (render-result (getf plist :result)) :details details))
          (result
           (pig:tool-result (format nil "Autolith job ~A: ~A (category ~A): ~A" (run-id run) (label status)
                                    (label (getf failure :category)) (or (getf failure :message) "no message"))
                            :is-error t :details details))
          (cancelled
           (pig:tool-result (format nil "Autolith job ~A was cancelled before it wrote a result." (run-id run)) :is-error t :details details))
          (t
           (pig:tool-result (format nil "Autolith exited with status ~D and wrote no result.~@[ Its diagnostics ended:~%~A~]"
                                    (pig:exec-result-exit-code exec) (let ((d (string-trim '(#\Newline #\Space) (tail diag 600)))) (and (plusp (length d)) d)))
                            :is-error t :details details)))))

;;; The other way in: a primary Autolith session. Its self.* tools (redefine, exercise, commit) are the ones a run-job child never has
;;; ("self.* tools are deliberately unavailable"), so Autolith can change its own running image only here.
;;; On Autolith 0.67.47+, piping the prompt to `autolith --permissions auto [--model M]` runs one primary-session submission in the
;;; world server (`world-client-run-script`) and prints the plain transcript. Before 0.67.47, `autolith --detached` +
;;; `localgroup tell/status/kill` is used.

(defun data-directory ()
  (let ((xdg (sb-ext:posix-getenv "XDG_DATA_HOME")))
    (format nil "~A/autolith" (if (and xdg (plusp (length xdg)) (char= (char xdg 0) #\/)) xdg (format nil "~A/.local/share" (sb-ext:posix-getenv "HOME"))))))

(defun conversation-text (id)
  "The segments of conversation ID, in order."
  (let ((files (sort (directory (format nil "~A/conversations/~A/*.sexp" (data-directory) id)) #'string< :key #'namestring)))
    (apply #'concatenate 'string (mapcar #'slurp files))))

(defun apply-record (run record)
  "Fold one conversation record into RUN: a tool call starts a tool, its :tool-result ends it, a :provider record carries one request's usage,
and the last assistant message with text is the answer."
  (flet ((tool-name (x) (and (stringp x) x)))
    (case (first record)
      (:tool-result
       (let ((tool (tool-name (getf (rest record) :tool))) (output (getf (rest record) :output)))
         (setf (run-tool run) nil)
         (incf (run-tools-finished run))
         (unless (eq (getf (rest record) :status) :ok) (incf (run-tools-failed run)))
         (setf (run-notes run) (append (run-notes run)
                                       (list (format nil "~A ~(~A~): ~A" tool (getf (rest record) :status)
                                                    (if (stringp output) (subseq output 0 (or (position #\Newline output :end (min (length output) 160)) (min (length output) 160))) "")))))))
      (:provider-item
       (let ((json (getf (rest record) :wire-json)))
         (when (stringp json)
           (cond ((search "\"type\":\"function_call\"," json)
                  (setf (run-tool run) (or (tool-name (getf (rest record) :tool-label)) "tool"))
                  (incf (run-tools-started run)))
                 ((and (search "\"role\":\"assistant\"" json) (search "\"output_text\"" json))
                  (let ((parts (loop for part across (pig:jget (pig:from-json json) "content")
                                     when (equal (pig:jget part "type") "output_text") collect (pig:jget part "text"))))
                    (when parts (setf (run-answer run) (format nil "~{~A~^~%~}" parts)))))))))
      (:provider
       (let* ((meta (getf (rest record) :metadata)) (usage (getf meta :usage)))
         (setf (gethash "session" (run-usage run))
               (list (+ (or (first (gethash "session" (run-usage run))) 0) (or (second (assoc "input_tokens" usage :test #'equal)) 0))
                     (+ (or (second (gethash "session" (run-usage run))) 0) (or (second (assoc "output_tokens" usage :test #'equal)) 0))
                     (max (or (getf meta :request-number) 0) (or (third (gethash "session" (run-usage run))) 0)))))))))

(defvar *autolith-cli-style* nil
  "Cached Autolith CLI style: :top-level (>= 0.67.47) or :localgroup (< 0.67.47), from the first `autolith --version` that answered.")

(defvar *autolith-job-mode* nil
  "Cached Autolith job mode: :run-job (< 0.68.0, where `autolith run-job` exists) or :scripted (>= 0.68.0), from the first `autolith --version` that answered.")

(defun parse-autolith-version (text)
  "Parse `autolith version X.Y.Z` (or bare `X.Y.Z`) into a list of integers, or NIL."
  (when (stringp text)
    (let* ((trimmed (string-trim '(#\Space #\Tab #\Newline #\Return) text))
           (marker (search "version " trimmed))
           (start (if marker (+ marker 8) 0))
           (parts '()))
      (loop while (< start (length trimmed))
            do (let ((end (or (position-if-not #'digit-char-p trimmed :start start) (length trimmed))))
                 (when (= end start) (return))
                 (push (parse-integer trimmed :start start :end end) parts)
                 (if (and (< end (length trimmed)) (char= (char trimmed end) #\.))
                     (setf start (1+ end))
                     (return))))
      (nreverse parts))))

(defun version>= (a b)
  "True when integer version list A is greater than or equal to B."
  (loop for rest-a = a then (rest rest-a)
        for rest-b = b then (rest rest-b)
        while (or rest-a rest-b)
        for va = (or (first rest-a) 0)
        for vb = (or (first rest-b) 0)
        do (cond ((> va vb) (return t))
                 ((< va vb) (return nil)))
        finally (return t)))

(defun cli-style-for-version (version-text)
  "Return :localgroup for Autolith < 0.67.47, else :top-level (the 0.67.47+ CLI where status/tell/pause are top-level)."
  (let ((parsed (parse-autolith-version version-text)))
    (if (and parsed (not (version>= parsed '(0 67 47))))
        :localgroup
        :top-level)))

(defun autolith-cli-style (ctx)
  "Whether this Autolith uses :top-level (>= 0.67.47) or :localgroup (< 0.67.47). Only an answered probe is cached: a probe that fails
(Autolith not installed yet, not on PATH) is asked again next time and assumes :top-level meanwhile."
  (or *autolith-cli-style*
      (let ((res (ignore-errors (pig:ctx-exec ctx "autolith" :args '("--version")))))
        (if (and res (zerop (pig:exec-result-exit-code res)))
            (setf *autolith-cli-style* (cli-style-for-version (pig:exec-result-stdout res)))
            :top-level))))

(defun job-mode-for-version (version-text)
  "Return :run-job for Autolith < 0.68.0 (where `autolith run-job` exists), else :scripted.
Unknown or unparseable versions assume :scripted, the newer CLI without run-job."
  (let ((parsed (parse-autolith-version version-text)))
    (if (and parsed (not (version>= parsed '(0 68 0))))
        :run-job
        :scripted)))

(defun autolith-job-mode (ctx)
  "Whether this Autolith runs jobs through :run-job (< 0.68.0) or the :scripted primary session (>= 0.68.0).
Only an answered probe is cached: a failed probe is asked again next time and assumes :scripted meanwhile."
  (or *autolith-job-mode*
      (let ((res (ignore-errors (pig:ctx-exec ctx "autolith" :args '("--version")))))
        (if (and res (zerop (pig:exec-result-exit-code res)))
            (setf *autolith-job-mode* (job-mode-for-version (pig:exec-result-stdout res)))
            :scripted))))

;;; The argv of the pre-0.67.47 detached-session commands; 0.67.47+ uses the scripted path, which needs none of them.

(defun status-args () (list "localgroup" "status" "--sexp"))

(defun tell-args (id prompt) (list "localgroup" "tell" "--" id prompt))

(defun stop-session-args (id) (list "localgroup" "kill" "--" id))

(defun detached-args (model)
  (append (list "--detached" "--permissions" "auto") (and model (list "--model" model))))

(defun scripted-session-args (model &optional (permissions "auto"))
  "Return the CLI argv for running a primary Autolith session with scripted stdin on Autolith >= 0.67.47."
  (append (list "--permissions" (or permissions "auto")) (and model (list "--model" model))))

(defun run-job-args (permissions job out)
  (list "--permissions" permissions "run-job" "--input" job "--output" out "--events" "sexp"))

(defun session-id (text)
  "The session id in `Conversation 3-2XYLzs  PID 123`: the displayed id without its hyphen."
  (let ((start (search "Conversation " text)))
    (when start
      (let* ((from (+ start 13)) (end (or (position-if (lambda (c) (member c '(#\Space #\Newline))) text :start from) (length text))))
        (remove #\- (subseq text from end))))))

(defun session-state (ctx id &key (timeout 15000))
  "The :STATE of session ID from `autolith localgroup status --sexp` as a lower-case string, or NIL."
  (let* ((res (pig:ctx-exec ctx "autolith" :args (status-args) :timeout timeout))
         (status (pig:exec-result-stdout res)))
    (dolist (form (ignore-errors (read-data-forms status 0)))
      (when (and (consp form) (equal (getf (rest form) :session-id) id))
        (return (label (getf (rest form) :state)))))))

(defun stop-session (id)
  "Stop active work in session ID. A run-program, not ctx-exec: after Esc the request is cancelled and the host refuses further calls."
  (ignore-errors (sb-ext:run-program "autolith" (stop-session-args id) :search t :output nil :error nil :input nil)))

(defun split-lines (text)
  "TEXT split on newlines, without line terminators."
  (loop with start = 0
        with acc = '()
        for nl = (position #\Newline text :start start)
        do (push (subseq text start (or nl (length text))) acc)
        while nl
        do (setf start (1+ nl))
        finally (return (nreverse acc))))

(defun extract-script-answer (stdout)
  "Extract the answer/transcript from `autolith` scripted-stdin output.
Autolith >= 0.67.47 echoes the submitted prompt as a `› ...` line, then prints `● <tool>` tool-call lines and transcript text;
strip the prompt echo and keep the rest (including any tool markers and multi-line answers)."
  (let* ((prompt-prefix (concatenate 'string (string (code-char #x203a)) " "))
         (lines (split-lines stdout))
         (after-prompt (loop for tail on lines
                             when (and (>= (length (first tail)) (length prompt-prefix))
                                       (string= (subseq (first tail) 0 (length prompt-prefix)) prompt-prefix))
                               return (rest tail)))
         (body (or after-prompt lines))
         (text (string-trim '(#\Newline #\Return #\Space #\Tab)
                            (format nil "~{~A~^~%~}" body))))
    (and (plusp (length text)) text)))

(defparameter *script-launcher*
  "set -m; prompt_file=$1; diag=$2; shift 2
\"$@\" <\"$prompt_file\" 2>\"$diag\" & pid=$!
trap 'kill -TERM -- -$pid 2>/dev/null; { sleep 4; kill -KILL -- -$pid 2>/dev/null; } & wait $pid; exit 143' TERM
wait $pid; exit $?"
  "Runs a scripted primary Autolith session in its own process group with the prompt on stdin (so leading dashes are never parsed as options).
On SIGTERM (Esc) Autolith's script client unwinds and closes the channel it opened, unless another terminal has attached to it since.")

(defun script-submission (prompt)
  "PROMPT as the one stdin line Autolith's script reader submits as prose. The reader submits each line, so newlines become spaces. Autolith
evaluates a submission that starts with `(` (and a following line until the form closes), or `?` and a space, as Lisp, and drops one that
starts with `/` (`input-message` in src/application/input-work.lisp), so such a prompt, which may come from the model, is sent after `Task: `."
  (let ((line (string-left-trim '(#\Space #\Tab) (substitute #\Space #\Newline (substitute #\Space #\Return prompt)))))
    (when (zerop (length line)) (error "prompt is empty"))
    (if (find (char line 0) "(?/") (concatenate 'string "Task: " line) line)))

(defun note-result (result note)
  "Attach NOTE to the content and details of tool result RESULT."
  (when note
    (let ((content (gethash "content" result)))
      (when (stringp content)
        (setf (gethash "content" result)
              (if (plusp (length content))
                  (format nil "~A~%~%~A" content note)
                  note))))
    (let ((details (gethash "details" result)))
      (when (hash-table-p details)
        (setf (gethash "note" details) note))))
  result)

(defun run-autolith-scripted (ctx prompt model timeout permissions &key (kind "session") role-note)
  "Run one primary Autolith session on Autolith >= 0.67.47 via scripted stdin (world-client-run-script).
PERMISSIONS selects `--permissions`; KIND names the operation in messages; ROLE-NOTE is appended to the result when present."
  (let* ((dir (validate-temp-dir (pig:ctx-exec ctx "mktemp" :args '("-d" "-t" "autolith-session.XXXXXX"))))
         (id (format nil "pig-~(~36R~)" (random (expt 36 6) (make-random-state t))))
         (run (setf *last-run* (make-run :id id :state "running")))
         (prompt-file (concatenate 'string dir "/prompt.txt"))
         (diag (concatenate 'string dir "/diagnostics.log")))
    (unwind-protect
         (progn
           (with-open-file (out prompt-file :direction :output :if-exists :supersede :external-format :utf-8)
             (write-string (script-submission prompt) out)
             (terpri out))
           (ignore-errors (show ctx run))
           (let* ((exec (pig:ctx-exec ctx "bash"
                                      :args (append (list "-c" *script-launcher* "bash" prompt-file diag "autolith")
                                                    (scripted-session-args model permissions))
                                      :timeout (* 1000 timeout)))
                  (answer (extract-script-answer (pig:exec-result-stdout exec)))
                  (details (pig:obj "runId" id "mode" "scripted" "permissions" (or permissions "auto") "seconds" (run-seconds run))))
             (note-result
              (cond ((pig:ctx-cancelled-p ctx)
                     (setf (run-state run) "cancelled")
                     (pig:tool-result (format nil "Autolith ~A ~A was cancelled." kind id) :is-error t :details details))
                    ((pig:exec-result-killed exec)
                     (setf (run-state run) "timed-out")
                     (pig:tool-result (format nil "Autolith ~A ~A did not finish within ~D seconds." kind id timeout) :is-error t :details details))
                    ((and (zerop (pig:exec-result-exit-code exec)) answer)
                     (setf (run-state run) "succeeded")
                     (pig:tool-result answer :details details))
                    ((zerop (pig:exec-result-exit-code exec))
                     (setf (run-state run) "done")
                     (pig:tool-result (format nil "Autolith ~A ~A finished without an answer." kind id) :is-error t :details details))
                    (t
                     (setf (run-state run) "failed")
                     (let ((d (string-trim '(#\Newline #\Space) (tail (slurp diag) 600))))
                       (pig:tool-result (format nil "Autolith ~A exited with status ~D.~@[ Diagnostics:~%~A~]"
                                                kind (pig:exec-result-exit-code exec) (and (plusp (length d)) d))
                                        :is-error t :details details))))
              role-note)))
      (unwind-protect
           (progn
             (when (member (run-state run) '("starting" "running") :test #'string=)
               (setf (run-state run) (if (ignore-errors (pig:ctx-cancelled-p ctx)) "cancelled" "done") (run-tool run) nil))
             (ignore-errors (pig:ctx-set-widget ctx "autolith" (widget-lines run))))
        (ignore-errors (sb-ext:delete-directory dir :recursive t))))))

(defun run-autolith-session-scripted (ctx prompt model timeout)
  "Run a primary Autolith session on Autolith >= 0.67.47 via scripted stdin (world-client-run-script)."
  (run-autolith-scripted ctx prompt model timeout "auto" :kind "session"))

(defun job-permissions (value)
  "Normalize the autolith_job permissions parameter: explicit auto/sandbox, default sandbox."
  (cond ((equal value "auto") "auto")
        ((equal value "sandbox") "sandbox")
        (t "sandbox")))

(defun run-autolith-job-scripted (ctx prompt role timeout permissions)
  "Run an autolith_job on Autolith >= 0.68.0 through the scripted primary-session CLI.
The obsolete child role is ignored with a note in the result and its metadata."
  (let ((note (and role
                   (format nil "Note: Autolith 0.68.0 and later removed run-job child roles; the role ~S was ignored and the job ran as a primary session." role))))
    (run-autolith-scripted ctx prompt nil timeout (or permissions "sandbox") :kind "job" :role-note note)))

(defun run-autolith-job (ctx prompt role timeout permissions)
  "Run an Autolith job and return the tool result.
On Autolith < 0.68.0 this uses `autolith run-job` and S-expression events; on >= 0.68.0 (and when the version is
unknown) it runs a scripted primary session with the prompt on stdin."
  (let ((permissions (or permissions "sandbox")))
    (ecase (autolith-job-mode ctx)
      (:run-job (run-autolith-job-legacy ctx prompt role timeout permissions))
      (:scripted (run-autolith-job-scripted ctx prompt role timeout permissions)))))

(defun run-autolith-session-legacy (ctx prompt model timeout)
  (let* ((exec-timeout (* 1000 (max 30 (min timeout 120))))
         (started-exec (pig:ctx-exec ctx "autolith" :args (detached-args model) :timeout exec-timeout))
         (started (pig:exec-result-stdout started-exec))
         (id (or (session-id started)
                 (error "autolith --detached printed no conversation id (exit ~D): ~A~@[~%~A~]"
                        (pig:exec-result-exit-code started-exec) started
                        (let ((err (string-trim '(#\Newline #\Space) (pig:exec-result-stderr started-exec))))
                          (and (plusp (length err)) err)))))
         (run (setf *last-run* (make-run :id id))) (stop (list nil)) (watcher nil))
    (unwind-protect
         (progn
           (setf watcher (spawn-watch ctx run stop (file-poller (lambda () (conversation-text id)) (lambda (record) (apply-record run record)) (lambda (e) (declare (ignore e)) (incf (run-warnings run))))))
           (let ((tell-exec (pig:ctx-exec ctx "autolith" :args (tell-args id prompt) :timeout exec-timeout)))
             (unless (zerop (pig:exec-result-exit-code tell-exec))
               (error "autolith tell failed (exit ~D): ~A"
                      (pig:exec-result-exit-code tell-exec)
                      (string-trim '(#\Newline #\Space) (concatenate 'string (pig:exec-result-stdout tell-exec) " " (pig:exec-result-stderr tell-exec))))))
           (let ((busy nil) (deadline (+ (get-internal-real-time) (* timeout internal-time-units-per-second))))
             (loop
               (let ((state (session-state ctx id :timeout (min 15000 (* 1000 (max 1 timeout))))))
                 (when state (setf (run-state run) state))
                 (when (and state (string/= state "idle")) (setf busy t))
                 (when (and (equal state "idle")
                            (or busy
                                (run-answer run)
                                (plusp (run-tools-finished run))
                                (plusp (run-total run 2))))
                   (return))
                 (when (> (get-internal-real-time) deadline) (setf (run-state run) "timed-out") (return))
                 (sleep 1.5))))
           (setf (car stop) t)
           (sb-thread:join-thread watcher :default nil)
           (setf watcher nil)
           (let ((details (pig:obj "sessionId" id "tools" (run-tools-started run) "requests" (run-total run 2)
                                   "inputTokens" (run-total run 0) "outputTokens" (run-total run 1) "seconds" (run-seconds run))))
             (cond ((equal (run-state run) "timed-out")
                    (pig:tool-result (format nil "Autolith session ~A did not finish within ~D seconds." id timeout) :is-error t :details details))
                   ((run-answer run)
                    (pig:tool-result (format nil "~A~%~%Tool results:~%~{~A~^~%~}" (run-answer run) (run-notes run)) :details details))
                   (t (pig:tool-result (format nil "Autolith session ~A went idle without an answer." id) :is-error t :details details)))))
      (unwind-protect
           (progn
             (setf (car stop) t)
             (when watcher (ignore-errors (sb-thread:join-thread watcher :default nil)))
             (when (member (run-state run) '("starting" "working" "active" "idle") :test #'string=)
               (setf (run-state run) (if (ignore-errors (pig:ctx-cancelled-p ctx)) "cancelled" "done") (run-tool run) nil)
               (ignore-errors (pig:ctx-set-widget ctx "autolith" (widget-lines run)))))
        (stop-session id)))))

(defun run-autolith-session (ctx prompt model timeout)
  (if (eq (autolith-cli-style ctx) :localgroup)
      (run-autolith-session-legacy ctx prompt model timeout)
      (run-autolith-session-scripted ctx prompt model timeout)))
;;; The extension.

(defun string-param (params key) (let ((v (gethash key params))) (and (stringp v) (plusp (length v)) v)))

(pig:define-extension "autolith-bridge"
  (:tool "autolith_job"
         "Hand a job to Autolith (Lambda Symbolics' Common Lisp coding agent) and wait for its result. On Autolith 0.68.0+ it runs a primary session with the prompt on scripted stdin; on older Autolith it runs a headless run-job child role with its own tools and model, showing live progress in a widget and returning a summary and evidence. Esc cancels it."
         (pig:obj "type" "object"
                  "properties" (pig:obj "prompt" (pig:obj "type" "string" "description" "What Autolith should do.")
                                        "role" (pig:obj "type" "string" "description" "Autolith child role: task (default), engineering, scout, reviewer, librarian, designer, sonic. Used only on Autolith < 0.68.0; ignored with a note on 0.68.0+.")
                                        "timeout" (pig:obj "type" "integer" "description" "Seconds Autolith may take (default 900).")
                                        "permissions" (pig:obj "type" "string" "enum" #("auto" "sandbox")
                                                               "description" "sandbox (default) runs shell commands in Autolith's sandbox; auto denies shell commands that need approval."))
                  "required" #("prompt"))
         (lambda (ctx params)
           (run-autolith-job ctx (or (string-param params "prompt") (error "prompt is required"))
                    (string-param params "role")
                    (let ((n (gethash "timeout" params))) (if (and (integerp n) (plusp n)) n 900))
                    (job-permissions (gethash "permissions" params)))))
  (:tool "autolith_session"
         "Hand a task to a primary Autolith session, the only kind with the self.redefine, self.exercise and self.commit tools: it changes its own running Lisp image, checks the change and commits it as a private image commit. It takes about a minute to start, then answers."
         (pig:obj "type" "object"
                  "properties" (pig:obj "prompt" (pig:obj "type" "string" "description" "What Autolith should change in itself.")
                                        "model" (pig:obj "type" "string" "description" "Autolith model, for example copilot/claude-sonnet-5.5 (default: Autolith's own default).")
                                        "timeout" (pig:obj "type" "integer" "description" "Seconds to wait (default 300)."))
                  "required" #("prompt"))
         (lambda (ctx params)
           (run-autolith-session ctx (or (string-param params "prompt") (error "prompt is required"))
                                 (string-param params "model")
                                 (let ((n (gethash "timeout" params))) (if (and (integerp n) (plusp n)) n 300)))))
  (:command "autolith" "Run an Autolith job from the prompt: /autolith [role=NAME] what to do (role is used only on Autolith < 0.68.0)"
            (lambda (ctx args)
              (let* ((text (string-trim " " args))
                     (role (and (> (length text) 5) (string= "role=" text :end2 5)
                                (subseq text 5 (or (position #\Space text) (length text)))))
                     (prompt (if role (string-left-trim " " (subseq text (or (position #\Space text) (length text)))) text)))
                (if (zerop (length prompt))
                    (pig:ctx-notify ctx "usage: /autolith [role=NAME] what to do" "warning")
                    (let ((result (run-autolith-job ctx prompt role 900 "sandbox")))
                      (pig:ctx-send-message ctx "autolith" (gethash "content" result)))))))
  (:on :agent-end
       (lambda (ctx data)
         (declare (ignore data))
         (when *last-run* (show-status ctx *last-run*))))
  (:on :session-start
       (lambda (ctx data)
         (declare (ignore data))
         (pig:ctx-set-status ctx "autolith" "autolith bridge ready"))))
