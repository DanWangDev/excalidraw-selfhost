package main

import (
	"context"
	"embed"
	_ "embed"
	"encoding/json"
	"excalidraw-complete/handlers/api/documents"
	"excalidraw-complete/handlers/api/firebase"
	"excalidraw-complete/handlers/api/kv"
	"excalidraw-complete/handlers/api/openai"
	"excalidraw-complete/handlers/auth"
	appmiddleware "excalidraw-complete/middleware"
	"excalidraw-complete/stores"
	"flag"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/joho/godotenv"
	"github.com/sirupsen/logrus"
	"github.com/zishang520/engine.io/v2/utils"
	socketio "github.com/zishang520/socket.io/v2/socket"
)

const (
	maxSocketPayloadSize = 1 << 20
	maxRoomIDLength      = 128
)

var roomIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type (
	UserToFollow struct {
		SocketId string `json:"socketId"`
		Username string `json:"username"`
	}

	OnUserFollowedPayload struct {
		UserToFollow UserToFollow `json:"userToFollow"`
		Action       string       `json:"action"`
	}
)

//go:embed all:frontend
var assets embed.FS

func handleUI() http.HandlerFunc {
	sub, err := fs.Sub(assets, "frontend")
	if err != nil {
		panic(err)
	}

	return func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == "/" || path == "" {
			path = "/index.html"
		}

		f, err := sub.Open(strings.TrimPrefix(path, "/"))
		if err != nil {
			if os.IsNotExist(err) && !strings.Contains(path, ".") {
				path = "/index.html"
				f, err = sub.Open("index.html")
			} else {
				http.NotFound(w, r)
				return
			}
		}
		if err != nil {
			http.Error(w, "File not found", http.StatusNotFound)
			return
		}
		defer f.Close()

		fileContent, err := io.ReadAll(f)
		if err != nil {
			http.Error(w, "Error reading file", http.StatusInternalServerError)
			return
		}

		backendHost := os.Getenv("EXCALIDRAW_BACKEND_HOST")
		if backendHost == "" {
			backendHost = r.Host
		}
		modifiedContent := strings.ReplaceAll(string(fileContent), "firestore.googleapis.com", backendHost)
		modifiedContent = strings.ReplaceAll(modifiedContent, "ssl=!0", "ssl=0")
		modifiedContent = strings.ReplaceAll(modifiedContent, "ssl:!0", "ssl:0")

		contentType := http.DetectContentType([]byte(modifiedContent))
		switch {
		case strings.HasSuffix(path, ".js"):
			contentType = "application/javascript"
		case strings.HasSuffix(path, ".html"):
			contentType = "text/html"
		case strings.HasSuffix(path, ".css"):
			contentType = "text/css"
		case strings.HasSuffix(path, ".wasm"):
			contentType = "application/wasm"
		case strings.HasSuffix(path, ".tsx"):
			contentType = "text/typescript"
		case strings.HasSuffix(path, ".png"):
			contentType = "image/png"
		case strings.HasSuffix(path, ".woff2"):
			contentType = "font/woff2"
		}

		w.Header().Set("Content-Type", contentType)
		if _, err := w.Write([]byte(modifiedContent)); err != nil {
			http.Error(w, "Error serving file", http.StatusInternalServerError)
			return
		}
	}
}

func setupRouter(store stores.Store, ioo *socketio.Server, allowedOrigins []string, enableOpenAI bool) *chi.Mux {
	r := chi.NewRouter()
	r.Use(chimiddleware.RealIP)
	r.Use(chimiddleware.RequestID)
	r.Use(chimiddleware.Logger)
	r.Use(chimiddleware.Recoverer)
	r.Use(appmiddleware.SecurityHeaders)
	r.Use(appmiddleware.StrictOrigin(allowedOrigins))

	r.Route("/v1/projects/{project_id}/databases/{database_id}", func(r chi.Router) {
		r.Post("/documents:commit", firebase.HandleBatchCommit())
		r.Post("/documents:batchGet", firebase.HandleBatchGet())
	})

	r.Route("/api/v2", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(appmiddleware.AuthJWT)
			r.Route("/kv", func(r chi.Router) {
				r.Get("/", kv.HandleListCanvases(store))
				r.Route("/{key}", func(r chi.Router) {
					r.Get("/", kv.HandleGetCanvas(store))
					r.Put("/", kv.HandleSaveCanvas(store))
					r.Delete("/", kv.HandleDeleteCanvas(store))
				})
			})
			r.Post("/post/", documents.HandleCreate(store))

			if enableOpenAI {
				r.Route("/chat", func(r chi.Router) {
					r.Post("/completions", openai.HandleChatCompletion())
				})
			}
		})

		r.Route("/{id}", func(r chi.Router) {
			r.Get("/", documents.HandleGet(store))
		})
	})

	r.Route("/auth", func(r chi.Router) {
		r.Get("/login", auth.HandleLogin)
		r.Get("/callback", auth.HandleCallback)
	})

	r.Mount("/socket.io/", appmiddleware.AuthJWT(ioo.ServeHandler(nil)))
	r.NotFound(handleUI())
	return r
}

func setupSocketIO() *socketio.Server {
	opts := socketio.DefaultServerOptions()
	opts.SetMaxHttpBufferSize(5_000_000)
	opts.SetPath("/socket.io")
	opts.SetAllowEIO3(true)

	ioo := socketio.NewServer(nil, opts)
	ioo.On("connection", func(clients ...any) {
		socket, ok := clients[0].(*socketio.Socket)
		if !ok {
			utils.Log().Println("rejecting socket connection with unexpected client type")
			return
		}

		me := socket.Id()
		myRoom := socketio.Room(me)
		ioo.To(myRoom).Emit("init-room")
		utils.Log().Printf("init room %v\n", myRoom)

		socket.On("join-room", func(datas ...any) {
			roomID, ok := socketStringArg(datas, 0)
			if !ok || !isValidRoomID(roomID) {
				utils.Log().Printf("rejecting invalid join-room payload from %v\n", me)
				return
			}

			room := socketio.Room(roomID)
			utils.Log().Printf("Socket %v has joined %v\n", me, room)
			socket.Join(room)
			ioo.In(room).FetchSockets()(func(usersInRoom []*socketio.RemoteSocket, _ error) {
				if len(usersInRoom) <= 1 {
					ioo.To(myRoom).Emit("first-in-room")
				} else {
					utils.Log().Printf("emit new user %v in room %v\n", me, room)
					socket.Broadcast().To(room).Emit("new-user", me)
				}

				newRoomUsers := make([]socketio.SocketId, 0, len(usersInRoom))
				for _, user := range usersInRoom {
					newRoomUsers = append(newRoomUsers, user.Id())
				}
				utils.Log().Printf("room %v has users %v\n", room, newRoomUsers)
				ioo.In(room).Emit("room-user-change", newRoomUsers)
			})
		})

		socket.On("server-broadcast", func(datas ...any) {
			roomID, ok := socketStringArg(datas, 0)
			if !ok || !isValidRoomID(roomID) || !socketPayloadWithinLimit(datas, 1) || !socketPayloadWithinLimit(datas, 2) {
				utils.Log().Printf("rejecting invalid server-broadcast payload from %v\n", me)
				return
			}

			utils.Log().Printf("user %v sends update to room %v\n", me, roomID)
			socket.Broadcast().To(socketio.Room(roomID)).Emit("client-broadcast", datas[1], datas[2])
		})

		socket.On("server-volatile-broadcast", func(datas ...any) {
			roomID, ok := socketStringArg(datas, 0)
			if !ok || !isValidRoomID(roomID) || !socketPayloadWithinLimit(datas, 1) || !socketPayloadWithinLimit(datas, 2) {
				utils.Log().Printf("rejecting invalid server-volatile-broadcast payload from %v\n", me)
				return
			}

			utils.Log().Printf("user %v sends volatile update to room %v\n", me, roomID)
			socket.Volatile().Broadcast().To(socketio.Room(roomID)).Emit("client-broadcast", datas[1], datas[2])
		})

		socket.On("user-follow", func(datas ...any) {
			_ = datas
		})

		socket.On("disconnecting", func(datas ...any) {
			_ = datas
			for _, currentRoom := range socket.Rooms().Keys() {
				ioo.In(currentRoom).FetchSockets()(func(usersInRoom []*socketio.RemoteSocket, _ error) {
					otherClients := make([]socketio.SocketId, 0, len(usersInRoom))
					utils.Log().Printf("disconnecting %v from room %v\n", me, currentRoom)
					for _, userInRoom := range usersInRoom {
						if userInRoom.Id() != me {
							otherClients = append(otherClients, userInRoom.Id())
						}
					}
					if len(otherClients) > 0 {
						utils.Log().Printf("leaving user, room %v has users %v\n", currentRoom, otherClients)
						ioo.In(currentRoom).Emit("room-user-change", otherClients)
					}
				})
			}
		})

		socket.On("disconnect", func(datas ...any) {
			_ = datas
			socket.RemoveAllListeners("")
			socket.Disconnect(true)
		})
	})

	return ioo
}

func socketStringArg(datas []any, index int) (string, bool) {
	if len(datas) <= index {
		return "", false
	}
	value, ok := datas[index].(string)
	if !ok {
		return "", false
	}
	return value, true
}

func socketPayloadWithinLimit(datas []any, index int) bool {
	if len(datas) <= index {
		return false
	}
	payload, err := json.Marshal(datas[index])
	if err != nil {
		return false
	}
	return len(payload) <= maxSocketPayloadSize
}

func isValidRoomID(roomID string) bool {
	if len(roomID) == 0 || len(roomID) > maxRoomIDLength {
		return false
	}
	return roomIDPattern.MatchString(roomID)
}

func waitForShutdown(ioo *socketio.Server, server *http.Server) {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT)
	<-signals

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := server.Shutdown(ctx); err != nil {
		logrus.WithError(err).Warn("HTTP server shutdown returned an error")
	}
	ioo.Close(nil)
}

func main() {
	if err := godotenv.Load(); err != nil {
		logrus.Info("No .env file found")
	}

	listenAddress := flag.String("listen", ":3002", "The address to listen on.")
	logLevel := flag.String("loglevel", "info", "The log level (debug, info, warn, error).")
	flag.Parse()

	level, err := logrus.ParseLevel(*logLevel)
	if err != nil {
		logrus.Fatalf("Invalid log level: %v", err)
	}
	logrus.SetLevel(level)
	logrus.SetFormatter(&logrus.TextFormatter{FullTimestamp: true})

	auth.InitAuth()

	allowedOrigins, err := appmiddleware.LoadAllowedOriginsFromEnv()
	if err != nil {
		logrus.WithError(err).Fatal("Failed to load allowed origins")
	}

	openai.Init()
	store := stores.GetStore()
	ioo := setupSocketIO()
	router := setupRouter(store, ioo, allowedOrigins, openai.Enabled())

	server := &http.Server{
		Addr:              *listenAddress,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}

	logrus.WithFields(logrus.Fields{
		"addr":            *listenAddress,
		"allowed_origins": allowedOrigins,
		"openai_enabled":  openai.Enabled(),
	}).Info("starting server")

	go func() {
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logrus.WithField("event", "start server").Fatal(err)
		}
	}()

	waitForShutdown(ioo, server)
}
